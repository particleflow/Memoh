package computertarget

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/felinics/memoh/internal/deliverymeta"
)

// AdvanceRoundDelivery registers closed files on the bound endpoint. The
// execution receipt is advisory and does not establish delivery.
func (s *Service) AdvanceRoundDelivery(ctx context.Context, scope Scope, producer *deliverymeta.Plan, evidence map[string]BatchFile) error {
	if producer == nil || !producer.Valid() || producer.Task.BotID != scope.BotID || producer.Task.TargetID != scope.TargetID || producer.Task.UserID != scope.UserID {
		return ErrUnsupported
	}
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return err
	}
	if producer.Task.RootHash != deliverymeta.RootHash(target.WorkDir) {
		return ErrTargetChanged
	}
	var records []string
	for _, plan := range producer.FilePlans() {
		file, ok := evidence[plan.DeliveryID()]
		if !ok || file.Hash == "" || file.Size <= 0 {
			continue
		}
		if s.signUploadToken == nil {
			return ErrUnsupported
		}
		token := s.signUploadToken(deliverymeta.SelectionV1(plan.Task, "upload", file.Hash, file.Size, plan.Artifact.Mime))
		raw, err := json.Marshal(deliverymeta.Closed{Plan: plan, Closed: true, SHA256: file.Hash, SizeBytes: file.Size, UploadToken: token})
		if err != nil {
			return err
		}
		records = append(records, base64.StdEncoding.EncodeToString(raw))
	}
	if len(records) == 0 {
		return nil
	}
	if target.Producer.validate() != nil {
		return ErrUnsupported
	}
	_, err = c.native(ctx, scope, target, "pi.round.enqueue-result", map[string]any{"script": nativeProducerEnqueueScript(target.Producer, records)})
	return err
}

func nativeProducerEnqueueScript(p ProducerLocator, records []string) string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	var script strings.Builder
	script.WriteString("exec >/dev/null 2>&1\nPATH=\"/usr/bin:$PATH\"\nset -e\n")
	config := quote(p.ConfigDir)
	fmt.Fprintf(&script, "export HERDR_PLUGIN_CONFIG_DIR=%s HERDR_PLUGIN_STATE_DIR=%s\n", config, quote(p.StateDir))
	fmt.Fprintf(&script, `p="$(cygpath -u %s)"`+"\n", quote(p.ProgramPath))
	for _, record := range records {
		fmt.Fprintf(&script, `printf '%%s' %s | base64 -d | "$p" -action enqueue-result`+"\n", quote(record))
	}
	return script.String()
}
