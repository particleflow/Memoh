package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/felinics/memoh/internal/apperror"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/toolcontext"
)

type ComputerDeliveryHandler struct {
	async *computertask.AsyncDeliveryService
}

func NewAsyncComputerDeliveryHandler(service *computertask.AsyncDeliveryService) *ComputerDeliveryHandler {
	return &ComputerDeliveryHandler{async: service}
}

// RefusalTokenTargetFingerprint marks a 403 whose cause is target identity
// drift, not a rejected credential. Endpoint hosts read this header to keep the
// transfer host running instead of failing closed; the body stays generic and
// never carries cause details.
const RefusalTokenTargetFingerprint = "target_fingerprint_mismatch"

// markTransferRefusal reports a machine-readable refusal token for errors that
// endpoint hosts must classify by cause. It changes only headers; the status
// and Problem body come from the ordinary error path.
func markTransferRefusal(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		err := next(c)
		if err != nil && errors.Is(err, computertask.ErrDeliveryTargetDrift) {
			c.Response().Header().Set("Memoh-Transfer-Error", RefusalTokenTargetFingerprint)
		}
		return err
	}
}

func deliveryHTTPError(err error) error {
	status := http.StatusServiceUnavailable // Unknown outcome: query, never infer absence.
	switch {
	case errors.Is(err, computertask.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, computertask.ErrDeliveryBinding), errors.Is(err, computertask.ErrDenied), errors.Is(err, computertask.ErrDeliveryTargetDrift):
		status = http.StatusForbidden
	case errors.Is(err, computertask.ErrDeliveryConflict), errors.Is(err, computertask.ErrDeliveryVersion), errors.Is(err, computertask.ErrDeliveryAsset):
		status = http.StatusConflict
	case errors.Is(err, computertask.ErrDeliveryLimit):
		status = http.StatusTooManyRequests
	}
	// Keep the cause on the chain so group middleware can classify refusals.
	return echo.NewHTTPError(status).WithInternal(err)
}

func readDeliveryBody(c echo.Context, dest any) error {
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 4096)
	decoder := json.NewDecoder(c.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return apperror.FieldInvalid("reference", nil)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return apperror.FieldInvalid("reference", nil)
	}
	return nil
}

func (h *ComputerDeliveryHandler) commit(c echo.Context) error {
	var ref struct {
		computertask.DeliveryRequest
		Publication string `json:"publication,omitempty"`
		BotID       string `json:"bot_id,omitempty"`
	}
	if err := readDeliveryBody(c, &ref); err != nil {
		return err
	}
	if b, ok := toolcontext.HostComputerBinding(c.Request().Context()); !ok || b.BotID != ref.BotID {
		return deliveryHTTPError(computertask.ErrDeliveryBinding)
	}
	out, err := h.async.Commit(c.Request().Context(), c.Param("operation_id"), c.Param("delivery_id"), ref.DeliveryRequest, ref.Publication)
	if err != nil {
		return deliveryHTTPError(err)
	}
	if err := finishTaskDelivery(c, out); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, out)
}

func (h *ComputerDeliveryHandler) resolve(c echo.Context) error {
	var req struct {
		computertask.DeliveryRequest
		Cancel      bool   `json:"cancel"`
		Publication string `json:"publication,omitempty"`
		BotID       string `json:"bot_id,omitempty"`
	}
	if err := readDeliveryBody(c, &req); err != nil {
		return err
	}
	if b, ok := toolcontext.HostComputerBinding(c.Request().Context()); !ok || b.BotID != req.BotID {
		return deliveryHTTPError(computertask.ErrDeliveryBinding)
	}
	out, err := h.async.Resolve(c.Request().Context(), c.Param("operation_id"), c.Param("delivery_id"), req.DeliveryRequest, req.Publication, req.Cancel)
	if err != nil {
		return deliveryHTTPError(err)
	}
	if err := finishTaskDelivery(c, out); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, out)
}
