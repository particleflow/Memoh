package auth

import (
	"context"
	"fmt"
	"net/http"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	echojwt "github.com/labstack/echo-jwt/v4"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// UserSessionValidator revalidates an account-backed JWT against current
// server-side state before the request reaches a handler. sessionID identifies its device session.
type UserSessionValidator func(ctx context.Context, userID, sessionID string) error

const (
	claimSubject           = "sub"
	claimUserID            = "user_id"
	claimChannelIdentityID = "channel_identity_id"
	claimType              = "typ"
	claimSessionID         = "sid"
	claimBotID             = "bot_id"
	claimChatID            = "chat_id"
	claimRouteID           = "route_id"
	chatTokenType          = "chat_route"
)

// JWTMiddleware authenticates HS256 tokens. Account tokens require a device session.
// When configured, the validator checks that session against server-side state.
func JWTMiddleware(secret string, skipper middleware.Skipper, validators ...UserSessionValidator) echo.MiddlewareFunc {
	jwtMiddleware := echojwt.WithConfig(echojwt.Config{
		SigningKey:    []byte(secret),
		SigningMethod: "HS256",
		TokenLookup:   "header:Authorization:Bearer ,query:token",
		Skipper:       skipper,
		NewClaimsFunc: func(_ echo.Context) jwt.Claims {
			return jwt.MapClaims{}
		},
	})
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		validatedNext := func(c echo.Context) error {
			if skipper != nil && skipper(c) {
				return next(c)
			}
			if isChatRouteToken(c) {
				return next(c)
			}
			userID, err := UserIDFromContext(c)
			if err != nil {
				return err
			}
			sessionID, err := accountTokenSession(c)
			if err != nil {
				return err
			}
			if len(validators) > 0 && validators[0] != nil {
				if _, err := uuid.Parse(sessionID); err != nil {
					return echo.NewHTTPError(http.StatusUnauthorized, "token session is invalid")
				}
				if err := validators[0](c.Request().Context(), userID, sessionID); err != nil {
					return echo.NewHTTPError(http.StatusUnauthorized, "user session is no longer active")
				}
			}
			return next(c)
		}
		return jwtMiddleware(validatedNext)
	}
}

// UserIDFromContext extracts the user id from JWT claims.
func UserIDFromContext(c echo.Context) (string, error) {
	if isChatRouteToken(c) {
		return "", echo.NewHTTPError(http.StatusUnauthorized, "account token required")
	}
	token, ok := c.Get("user").(*jwt.Token)
	if !ok || token == nil || !token.Valid {
		return "", echo.NewHTTPError(http.StatusUnauthorized, "invalid token")
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return "", echo.NewHTTPError(http.StatusUnauthorized, "invalid token claims")
	}
	if userID := claimString(claims, claimUserID); userID != "" {
		return userID, nil
	}
	if userID := claimString(claims, claimSubject); userID != "" {
		return userID, nil
	}
	return "", echo.NewHTTPError(http.StatusUnauthorized, "user id missing")
}

// RawTokenFromContext returns the token the middleware validated, as it
// arrived, whether from the Authorization header or the token query parameter.
// It is empty when the request carries no valid token.
func RawTokenFromContext(c echo.Context) string {
	token, ok := c.Get("user").(*jwt.Token)
	if !ok || token == nil || !token.Valid {
		return ""
	}
	return token.Raw
}

func claimString(claims jwt.MapClaims, key string) string {
	raw, ok := claims[key]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	default:
		return fmt.Sprint(raw)
	}
}
