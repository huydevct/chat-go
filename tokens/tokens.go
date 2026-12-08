// Package tokens issues the short-lived access tokens (JWT, HS256) that the
// API and the WebSocket gateway accept, and the long-lived refresh tokens that
// trade for new ones. See docs/adr/0010-security.md.
package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.laravel.com/date"
	"go.laravel.com/db"
)

var (
	ErrInvalidToken   = errors.New("tokens: invalid token")
	ErrMissingSecret  = errors.New("tokens: JWT_SECRET is not set")
	ErrRefreshReused  = errors.New("tokens: refresh token was already used")
	ErrRefreshExpired = errors.New("tokens: refresh token expired")
)

const issuer = "chat-go"

type Issuer struct {
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
}

func NewIssuer(secret string, accessTTL, refreshTTL time.Duration) *Issuer {
	return &Issuer{secret: []byte(secret), accessTTL: accessTTL, refreshTTL: refreshTTL}
}

// Claims is what an access token proves: who the caller is. Nothing in it is
// trusted for authorization beyond the user id.
type Claims struct {
	UserID int64
	Name   string
}

type Pair struct {
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	TokenType        string    `json:"token_type"`
}

type accessClaims struct {
	Name string `json:"name"`
	jwt.RegisteredClaims
}

func (i *Issuer) Access(now time.Time, userID int64, name string) (string, time.Time, error) {
	if len(i.secret) == 0 {
		return "", time.Time{}, ErrMissingSecret
	}
	expires := now.Add(i.accessTTL)

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		Name: name,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	})
	signed, err := token.SignedString(i.secret)

	return signed, expires, err
}

func (i *Issuer) Parse(raw string, now time.Time) (Claims, error) {
	if len(i.secret) == 0 {
		return Claims{}, ErrMissingSecret
	}

	var claims accessClaims
	_, err := jwt.ParseWithClaims(raw, &claims, func(*jwt.Token) (any, error) { return i.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || id <= 0 {
		return Claims{}, ErrInvalidToken
	}

	return Claims{UserID: id, Name: claims.Name}, nil
}

// Issue creates an access token and a new refresh token for the user.
func (i *Issuer) Issue(ctx context.Context, userID int64, name string) (Pair, error) {
	now := date.Now(ctx).UTC()

	access, accessExpires, err := i.Access(now, userID, name)
	if err != nil {
		return Pair{}, err
	}

	refresh, err := randomToken()
	if err != nil {
		return Pair{}, err
	}
	refreshExpires := now.Add(i.refreshTTL)

	_, err = db.Exec(ctx,
		"insert into refresh_tokens (user_id, token_hash, expires_at, created_at) values (?, ?, ?, ?)",
		userID, hash(refresh), refreshExpires, now)
	if err != nil {
		return Pair{}, fmt.Errorf("store refresh token: %w", err)
	}

	return Pair{
		AccessToken:      access,
		AccessExpiresAt:  accessExpires,
		RefreshToken:     refresh,
		RefreshExpiresAt: refreshExpires,
		TokenType:        "Bearer",
	}, nil
}

type refreshRow struct {
	ID        int64
	UserID    int64
	Name      string
	ExpiresAt time.Time
	RevokedAt *time.Time
}

// Rotate trades a refresh token for a new pair. Each refresh token works once:
// presenting a used one again means it leaked, so every session of that user
// is revoked (refresh token reuse detection).
func (i *Issuer) Rotate(ctx context.Context, refresh string) (Pair, error) {
	now := date.Now(ctx)

	type outcome struct {
		row    refreshRow
		reused bool
	}
	result, err := db.TransactionValue(ctx, func(ctx context.Context) (outcome, error) {
		row, err := db.SelectOne[refreshRow](ctx, `
			select t.id, t.user_id, u.name, t.expires_at, t.revoked_at
			from refresh_tokens t join users u on u.id = t.user_id
			where t.token_hash = ? for update of t`, hash(refresh))
		if db.IsNotFound(err) {
			return outcome{}, ErrInvalidToken
		}
		if err != nil {
			return outcome{}, err
		}

		if row.RevokedAt != nil {
			_, err := db.Exec(ctx,
				"update refresh_tokens set revoked_at = ? where user_id = ? and revoked_at is null", now, row.UserID)

			return outcome{row: row, reused: true}, err
		}
		if now.After(row.ExpiresAt) {
			return outcome{}, ErrRefreshExpired
		}

		_, err = db.Exec(ctx, "update refresh_tokens set revoked_at = ? where id = ?", now, row.ID)

		return outcome{row: row}, err
	})
	if err != nil {
		return Pair{}, err
	}
	if result.reused {
		return Pair{}, ErrRefreshReused
	}
	row := result.row

	return i.Issue(ctx, row.UserID, row.Name)
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}

	return hex.EncodeToString(buf), nil
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}
