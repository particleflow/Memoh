package main

import (
	"testing"

	"github.com/google/uuid"
)

// Pin current behavior: the replacement acts for its operator. A retry keeps
// the original message's attribution, while an edit supplies new input.
func TestPostgresReplacementPinsCurrentActorAndSource(t *testing.T) {
	for _, operation := range []string{"retry", "edit"} {
		t.Run(operation, func(t *testing.T) {
			s := newEffectLoop(t, runEntryNamed(operation))
			f := s.f
			author := uuid.NewString()
			if _, err := f.pool.Exec(f.ctx, `INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, author, "source-"+author); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = f.pool.Exec(f.ctx, `DELETE FROM users WHERE id=$1`, author) })
			s.userID = author
			cmd := s.command("original request")
			cmd.ActorAccountID = author
			if code := s.startTurn(cmd); code != "" {
				t.Fatalf("original run: %s", code)
			}
			text, wantSource := "", author
			if operation == "edit" {
				text, wantSource = "edited request", f.ownerUserID
			}
			if code := s.replaceLatest(s.replacement(text)); code != "" {
				t.Fatalf("replacement: %s", code)
			}
			var actor, source string
			if err := f.pool.QueryRow(f.ctx, `SELECT input_json #>> '{resume,actor_account_id}', input_json #>> '{resume,input_source,user_id}' FROM session_runs WHERE session_id=$1 ORDER BY created_at DESC LIMIT 1`, f.sessionID).Scan(&actor, &source); err != nil {
				t.Fatal(err)
			}
			if actor != f.ownerUserID || source != wantSource {
				t.Fatalf("actor/source = %s/%s, want %s/%s", actor, source, f.ownerUserID, wantSource)
			}
		})
	}
}
