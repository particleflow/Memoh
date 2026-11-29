package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/felinics/memoh/internal/accounts"
	"github.com/felinics/memoh/internal/apperror"
	"github.com/felinics/memoh/internal/auth"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/errs"
)

const authSessionRevokeLogout = "logout"

// AccountSessionValidator revalidates account tokens for the JWT middleware.
// The account must be active, and the token's device session must be live and
// belong to that account.
func AccountSessionValidator(accountService *accounts.Service, sessions dbstore.AuthSessionStore) auth.UserSessionValidator {
	return func(ctx context.Context, userID, sessionID string) error {
		if err := accountService.ValidateSession(ctx, userID); err != nil {
			return err
		}
		if sessions == nil {
			return errors.New("auth session store not configured")
		}
		return sessions.GetActiveAuthSession(ctx, sessionID, userID)
	}
}

func (h *AuthHandler) configured() error {
	if h.accountService == nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "user service not configured")
	}
	if h.sessions == nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "auth session store not configured")
	}
	if strings.TrimSpace(h.jwtSecret) == "" {
		return echo.NewHTTPError(http.StatusInternalServerError, "jwt secret not configured")
	}
	if h.expiresIn <= 0 {
		return echo.NewHTTPError(http.StatusInternalServerError, "jwt expiry not configured")
	}
	if h.refreshIdleTTL <= 0 {
		return echo.NewHTTPError(http.StatusInternalServerError, "refresh token idle ttl not configured")
	}
	return nil
}

type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"` //nolint:gosec // intentional: JSON request field carrying the device session credential
}

type RefreshResponse struct {
	AccessToken      string `json:"access_token"` //nolint:gosec // intentional: JWT is the purpose of this response field
	TokenType        string `json:"token_type"`
	ExpiresAt        string `json:"expires_at"`
	RefreshToken     string `json:"refresh_token"` //nolint:gosec // intentional: the device session credential is returned unchanged
	RefreshExpiresAt string `json:"refresh_expires_at"`
}

// Refresh godoc
// @Summary Refresh Token
// @Description Exchange a device session refresh token for a new access token. The refresh token is returned unchanged and its session expiry slides forward.
// @Tags auth
// @Param payload body RefreshRequest true "Refresh request"
// @Success 200 {object} RefreshResponse
// @Failure 400 {object} server.Problem
// @Failure 401 {object} server.Problem
// @Failure 500 {object} server.Problem
// @Failure 503 {object} server.Problem
// @Router /auth/refresh [post].
func (h *AuthHandler) Refresh(c echo.Context) error {
	if err := h.configured(); err != nil {
		return err
	}
	var req RefreshRequest
	if err := c.Bind(&req); err != nil {
		return err
	}
	// Only a refresh token that is wrong answers 401. A database or other
	// infrastructure failure answers 503 and never revokes the session, so an
	// outage does not log devices out.
	sessionID, secret, ok := auth.ParseRefreshToken(req.RefreshToken)
	if !ok {
		return invalidRefreshToken()
	}
	ctx := c.Request().Context()
	session, err := h.sessions.GetAuthSessionByID(ctx, sessionID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return invalidRefreshToken()
		}
		return apperror.Wrap(apperror.CodeHTTPServiceUnavailable, err, nil)
	}
	if !auth.RefreshSecretMatches(secret, session.RefreshHash) {
		return invalidRefreshToken()
	}
	if err := h.accountService.ValidateSession(ctx, session.UserID); err != nil {
		if errors.Is(err, accounts.ErrInactiveAccount) {
			return invalidRefreshToken()
		}
		return apperror.Wrap(apperror.CodeHTTPServiceUnavailable, err, nil)
	}
	now := time.Now().UTC()
	if !session.RevokedAt.IsZero() || !session.ExpiresAt.After(now) {
		return invalidRefreshToken()
	}
	refreshExpiresAt := now.Add(h.refreshIdleTTL)
	touched, err := h.sessions.TouchAuthSession(ctx, session.ID, refreshExpiresAt)
	if err != nil {
		return apperror.Wrap(apperror.CodeHTTPServiceUnavailable, err, nil)
	}
	// Zero rows: the session was revoked or expired after it was read.
	if touched != 1 {
		return invalidRefreshToken()
	}
	token, expiresAt, err := auth.GenerateSessionToken(session.UserID, session.ID, h.jwtSecret, h.expiresIn)
	if err != nil {
		return errs.Wrap(err, "generate token")
	}

	return c.JSON(http.StatusOK, RefreshResponse{
		AccessToken:      token,
		TokenType:        "Bearer",
		ExpiresAt:        expiresAt.Format(time.RFC3339),
		RefreshToken:     auth.FormatRefreshToken(session.ID, secret),
		RefreshExpiresAt: refreshExpiresAt.Format(time.RFC3339),
	})
}

type LogoutRequest struct {
	RefreshToken string `json:"refresh_token"` //nolint:gosec // intentional: JSON request field carrying the device session credential
}

// Logout godoc
// @Summary Logout
// @Description Revoke the device session of a refresh token. An unknown, mismatched or already revoked refresh token also answers 204.
// @Tags auth
// @Param payload body LogoutRequest true "Logout request"
// @Success 204 "No Content"
// @Failure 400 {object} server.Problem
// @Failure 500 {object} server.Problem
// @Failure 503 {object} server.Problem
// @Router /auth/logout [post].
func (h *AuthHandler) Logout(c echo.Context) error {
	if h.sessions == nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "auth session store not configured")
	}
	var req LogoutRequest
	if err := c.Bind(&req); err != nil {
		return err
	}
	sessionID, secret, ok := auth.ParseRefreshToken(req.RefreshToken)
	if !ok {
		return c.NoContent(http.StatusNoContent)
	}
	ctx := c.Request().Context()
	session, err := h.sessions.GetAuthSessionByID(ctx, sessionID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return c.NoContent(http.StatusNoContent)
		}
		return apperror.Wrap(apperror.CodeHTTPServiceUnavailable, err, nil)
	}
	if !auth.RefreshSecretMatches(secret, session.RefreshHash) {
		return c.NoContent(http.StatusNoContent)
	}
	if _, err := h.sessions.RevokeAuthSession(ctx, session.ID, session.UserID, authSessionRevokeLogout); err != nil {
		return apperror.Wrap(apperror.CodeHTTPServiceUnavailable, err, nil)
	}
	return c.NoContent(http.StatusNoContent)
}

func invalidRefreshToken() error {
	return echo.NewHTTPError(http.StatusUnauthorized, "invalid refresh token")
}
