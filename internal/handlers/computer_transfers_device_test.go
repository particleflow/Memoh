package handlers

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/server"
)

func TestUploadTokenResumesOriginalReceipt(t *testing.T) {
	f := newDeliveryHTTPFixture()
	id := f.id
	ref := computertask.DeliveryRequest{Version: 1, Direction: "upload", ContentHash: strings.Repeat("a", 64), SizeBytes: 7, Mime: "text/plain"}
	assets := media.NewService(nil, nil)
	base := computertask.NewDeliveryService(func(_ context.Context, apply func(computertask.DeliveryTransaction) error) error {
		return apply(computertask.DeliveryTransaction{Store: f, Authorize: func(context.Context, computertask.DeliveryIdentity) (computertarget.Target, error) {
			return f.target, nil
		}})
	}, assets)
	tokens := deliverymeta.NewUploadTokens("fixture-signing-key")
	reads := 0
	verifier := UploadTokenVerifier{Tokens: tokens, Resolve: func(_ context.Context, got computertask.DeliveryIdentity) (computertask.VerifiedTransferDevice, error) {
		reads++
		if got.Binding != id.Binding || got.OperationID != id.OperationID || got.Attempt != id.Attempt || got.Generation != id.Generation {
			t.Fatal("unexpected runtime lookup selection")
		}
		return computertask.VerifiedTransferDevice{ConnectionID: f.target.ConnectionID, DeviceID: f.target.DeviceID, InstanceID: f.target.InstanceID}, nil
	}}
	log := slog.New(slog.DiscardHandler)
	h, err := NewDeviceComputerTransferHandler(t.Context(), base, &MessageHandler{mediaService: assets}, verifier, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := echo.New()
	e.HTTPErrorHandler = server.NewHTTPErrorHandler(log)
	path := ComputerTransferPrefix + "/:task_operation_id/:task_delivery_id/bots/:bot_id/media/uploads"
	// Exercise the real guard and receipt ledger without writing media files.
	e.POST(path, h.guard("create", func(c echo.Context) error {
		receipt, err := taskTransferCreate(c, ref.SizeBytes, ref.ContentHash, ref.Mime)
		if err != nil {
			return err
		}
		if receipt == "" {
			receipt = "receipt-" + c.Param("task_delivery_id")
			if err := base.FinishTransferUpload(c.Request().Context(), receipt); err != nil {
				return err
			}
		}
		return c.String(http.StatusOK, receipt)
	}))
	e.GET(path+"/:upload_id", h.guard("status", func(c echo.Context) error {
		return c.NoContent(http.StatusNoContent)
	}))
	b := id.Binding
	task := deliverymeta.Task{BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, TargetID: b.TargetID, RunID: b.RunID, OperationID: id.OperationID, Attempt: id.Attempt, Generation: id.Generation}
	selection := func(task deliverymeta.Task) []byte {
		return deliverymeta.SelectionV1(task, ref.Direction, ref.ContentHash, ref.SizeBytes, ref.Mime)
	}
	token := tokens.Sign(selection(task))
	request := func(method, delivery, suffix string, raw []byte, want int) string {
		t.Helper()
		url := ComputerTransferPrefix + "/" + id.OperationID + "/" + delivery + "/bots/" + b.BotID + "/media/uploads" + suffix
		req := httptest.NewRequestWithContext(t.Context(), method, url, nil)
		req.Header.Set("Authorization", "Memoh-Transfer "+token)
		req.Header.Set("Memoh-Transfer-Context", base64.RawURLEncoding.EncodeToString(raw))
		r := httptest.NewRecorder()
		e.ServeHTTP(r, req)
		if r.Code != want {
			t.Fatalf("%s %s gave %d, want %d: %s", method, delivery, r.Code, want, r.Body.String())
		}
		return r.Body.String()
	}
	first := request(http.MethodPost, "device-one", "", selection(task), http.StatusOK)
	if reads != 1 || first != "receipt-device-one" {
		t.Fatal("expected one runtime lookup and the original receipt", reads, first)
	}
	again := request(http.MethodPost, "device-one", "", selection(task), http.StatusOK)
	if again != first || reads != 2 {
		t.Fatal("repeated request changed the original receipt or lookup count", again, reads)
	}
	second := request(http.MethodPost, "device-two", "", selection(task), http.StatusOK)
	if second == first {
		t.Fatal("second delivery reused the first receipt")
	}
	request(http.MethodGet, "device-two", "/"+first, selection(task), http.StatusForbidden)
	before := reads
	task.Attempt = strings.Repeat("0", 32)
	request(http.MethodGet, "device-two", "/"+second, selection(task), http.StatusUnauthorized)
	if reads != before {
		t.Fatal("invalid signature triggered a runtime lookup")
	}
}
