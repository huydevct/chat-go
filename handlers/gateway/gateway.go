package gateway

import (
	"net/http"
	"strings"

	"go.laravel.com/date"

	"app/services"
)

// Connect upgrades to the chat WebSocket. Browsers can't set headers on a
// WebSocket, so the access token may come as ?token= as well as a bearer
// header. It is a standard http.Handler so Laravel leaves the connection to
// it (the route has no timeout and reads no body).
var Connect = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	svc := services.From(r.Context())

	token := r.URL.Query().Get("token")
	if header := r.Header.Get("Authorization"); token == "" && strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimPrefix(header, "Bearer ")
	}

	claims, err := svc.Tokens.Parse(token, date.Now(r.Context()))
	if err != nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	svc.Hub.Serve(w, r, claims.UserID)
})
