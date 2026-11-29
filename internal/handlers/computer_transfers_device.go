package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/deliverymeta"
)

type TransferTokenVerifier interface {
	Verify(ctx context.Context, token string, selection []byte) (computertask.VerifiedTransferDevice, error)
}

type UploadTokenVerifier struct {
	Tokens  deliverymeta.UploadTokens
	Resolve func(context.Context, computertask.DeliveryIdentity) (computertask.VerifiedTransferDevice, error)
}

func (v UploadTokenVerifier) Verify(ctx context.Context, token string, raw []byte) (computertask.VerifiedTransferDevice, error) {
	if !v.Tokens.Verify(token, raw) {
		return computertask.VerifiedTransferDevice{}, computertask.ErrDenied
	}
	selection, err := decodeTransferSelection(raw)
	if err != nil {
		return computertask.VerifiedTransferDevice{}, err
	}
	device, err := v.Resolve(ctx, selection.Identity)
	if err != nil {
		return computertask.VerifiedTransferDevice{}, err
	}
	digest := sha256.Sum256([]byte(token))
	device.CredentialID = hex.EncodeToString(digest[:])
	return device, nil
}

func NewDeviceComputerTransferHandler(ctx context.Context, base *computertask.DeliveryService, files *MessageHandler, verifier TransferTokenVerifier, log *slog.Logger) (*ComputerTransferHandler, error) {
	h := &ComputerTransferHandler{base: base, files: files, tokenVerifier: verifier}
	if verifier == nil || base == nil || files == nil {
		return h, nil
	}
	var err error
	h.async, err = computertask.NewAsyncDeliveryService(ctx, base, h.checkIdentity, log)
	return h, err
}

// These are untrusted lookup selectors, never authenticated claims. The existing
// operation row, live target permissions, attempt/generation and reference CAS
// must all agree before any file action runs. They contain no credential.
type deviceTransferSelection struct {
	Identity  computertask.DeliveryIdentity `json:"identity"`
	Reference computertask.DeliveryRequest  `json:"reference"`
}

func (h *ComputerTransferHandler) authenticate(c echo.Context, credential string) (computertask.VerifiedTransfer, error) {
	ctx := c.Request().Context()
	if h.tokenVerifier == nil {
		return h.verifier.Verify(ctx, credential)
	}
	values := c.Request().Header.Values("Memoh-Transfer-Context")
	if len(values) != 1 || len(values[0]) > 6144 {
		return computertask.VerifiedTransfer{}, computertask.ErrDeliveryBinding
	}
	raw, err := base64.RawURLEncoding.DecodeString(values[0])
	if err != nil {
		return computertask.VerifiedTransfer{}, computertask.ErrDeliveryBinding
	}
	device, err := h.tokenVerifier.Verify(ctx, credential, raw)
	if err != nil || !device.Valid() {
		return computertask.VerifiedTransfer{}, computertask.ErrDenied
	}
	selection, err := decodeTransferSelection(raw)
	if err != nil {
		return computertask.VerifiedTransfer{}, err
	}
	selection.Identity.DeviceID, selection.Identity.InstanceID = device.DeviceID, device.InstanceID
	now := time.Now()
	return computertask.VerifiedTransfer{
		Device: device, Identity: selection.Identity, DeliveryID: c.Param("task_delivery_id"), Reference: selection.Reference,
		Audience: computertask.TransferAudience, CredentialID: device.CredentialID, IssuedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}, nil
}

func decodeTransferSelection(raw []byte) (deviceTransferSelection, error) {
	var selection deviceTransferSelection
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&selection) != nil || decoder.Decode(new(any)) != io.EOF {
		return deviceTransferSelection{}, computertask.ErrDeliveryBinding
	}
	return selection, nil
}
