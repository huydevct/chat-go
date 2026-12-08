package feature_test

import (
	"testing"

	"app/database/factories"
	"app/tests"
)

type authResponse struct {
	User struct {
		ID int64 `json:"id"`
	} `json:"user"`
	Tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	} `json:"tokens"`
}

func TestUsersRegisterAndGetTokens(t *testing.T) {
	client := tests.New(t)

	body := client.PostJSON("/api/auth/register", map[string]string{
		"name": "Ada", "email": "ada@example.com", "password": "password123",
	}).AssertCreated().AssertJSONMissingPath("user.password").JSON[authResponse]()

	client.WithToken(body.Tokens.AccessToken).GetJSON("/api/me").AssertOK().AssertJSONPath("email", "ada@example.com")
}

func TestRegistrationRejectsATakenEmail(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)

	client.PostJSON("/api/auth/register", map[string]string{
		"name": "Copy", "email": user.Email, "password": "password123",
	}).AssertStatus(422).AssertJSONPath("errors.email.0", "That email is already registered.")
}

func TestUsersLogInWithTheirPassword(t *testing.T) {
	client := tests.New(t)
	user := client.Create(factories.User)

	client.PostJSON("/api/auth/login", map[string]string{"email": user.Email, "password": "password"}).
		AssertOK().AssertJSONPath("user.id", float64(user.ID))
	client.PostJSON("/api/auth/login", map[string]string{"email": user.Email, "password": "wrong-password"}).
		AssertStatus(401)
}

func TestProtectedRoutesNeedAValidToken(t *testing.T) {
	client := tests.New(t)

	client.GetJSON("/api/conversations").AssertStatus(401)
	client.WithToken("not-a-jwt").GetJSON("/api/conversations").AssertStatus(401)
}

func TestRefreshTokensRotateAndRevokeEverythingWhenReused(t *testing.T) {
	client := tests.New(t)
	first := client.PostJSON("/api/auth/register", map[string]string{
		"name": "Ada", "email": "ada@example.com", "password": "password123",
	}).JSON[authResponse]()

	second := client.PostJSON("/api/auth/refresh", map[string]string{"refresh_token": first.Tokens.RefreshToken}).
		AssertOK().JSON[authResponse]()
	if second.Tokens.RefreshToken == first.Tokens.RefreshToken {
		t.Fatal("refresh token was not rotated")
	}

	client.PostJSON("/api/auth/refresh", map[string]string{"refresh_token": first.Tokens.RefreshToken}).AssertStatus(401)
	client.PostJSON("/api/auth/refresh", map[string]string{"refresh_token": second.Tokens.RefreshToken}).AssertStatus(401)
}
