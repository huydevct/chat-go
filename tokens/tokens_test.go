package tokens

import (
	"errors"
	"testing"
	"time"
)

func TestAccessTokensRoundTrip(t *testing.T) {
	issuer := NewIssuer("secret", time.Minute, time.Hour)
	now := time.Unix(1_800_000_000, 0)

	raw, _, err := issuer.Access(now, 42, "Ada")
	if err != nil {
		t.Fatal(err)
	}

	claims, err := issuer.Parse(raw, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != 42 || claims.Name != "Ada" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestExpiredAccessTokensAreRejected(t *testing.T) {
	issuer := NewIssuer("secret", time.Minute, time.Hour)
	now := time.Unix(1_800_000_000, 0)
	raw, _, _ := issuer.Access(now, 42, "Ada")

	if _, err := issuer.Parse(raw, now.Add(2*time.Minute)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}

func TestTokensSignedWithAnotherSecretAreRejected(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	raw, _, _ := NewIssuer("one", time.Minute, time.Hour).Access(now, 42, "Ada")

	if _, err := NewIssuer("two", time.Minute, time.Hour).Parse(raw, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want ErrInvalidToken", err)
	}
}
