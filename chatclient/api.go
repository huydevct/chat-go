// Package chatclient is a Go client for chat-go: the REST API plus a
// WebSocket session that implements the client half of the delivery
// guarantees (docs/flows.md): per-conversation seq tracking, gap detection
// and resync, duplicate dropping, resending unacknowledged sends with the
// same client_msg_id, and reconnecting with exponential backoff and jitter.
//
// The CLI (cmd/chatcli), the end-to-end tests, the load generator and the
// chaos test all use it, so they exercise the same logic a real app would.
package chatclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"app/models"
)

type Client struct {
	BaseURL string
	// Endpoints lists gateways to fail over to, in order, when BaseURL's
	// WebSocket can't be reached. In production a load balancer does this;
	// locally (two nodes, no balancer) the client does it itself.
	Endpoints []string
	HTTP      *http.Client
	Token     string
	User      User
}

type User struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type Tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

type Conversation struct {
	ID          int64   `json:"id"`
	Kind        string  `json:"kind"`
	Title       *string `json:"title"`
	LastSeq     int64   `json:"last_seq"`
	MemberCount int     `json:"member_count"`
	LastReadSeq int64   `json:"last_read_seq"`
	UnreadCount int64   `json:"unread_count"`
}

type Page struct {
	Messages []models.Message `json:"messages"`
	HasMore  bool             `json:"has_more"`
}

type APIError struct {
	Status  int
	Message string `json:"message"`
}

func (e *APIError) Error() string { return fmt.Sprintf("chat api: %d %s", e.Status, e.Message) }

func New(baseURL string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) Register(ctx context.Context, name, email, password string) error {
	return c.authenticate(ctx, "/api/auth/register", map[string]string{"name": name, "email": email, "password": password})
}

func (c *Client) Login(ctx context.Context, email, password string) error {
	return c.authenticate(ctx, "/api/auth/login", map[string]string{"email": email, "password": password})
}

func (c *Client) authenticate(ctx context.Context, path string, body any) error {
	var out struct {
		User   User   `json:"user"`
		Tokens Tokens `json:"tokens"`
	}
	if err := c.do(ctx, http.MethodPost, path, body, &out); err != nil {
		return err
	}
	c.User, c.Token = out.User, out.Tokens.AccessToken

	return nil
}

func (c *Client) Direct(ctx context.Context, otherID int64) (Conversation, error) {
	var out Conversation
	err := c.do(ctx, http.MethodPost, "/api/conversations", map[string]any{"kind": "direct", "user_id": otherID}, &out)

	return out, err
}

func (c *Client) Group(ctx context.Context, title string, memberIDs []int64) (Conversation, error) {
	var out Conversation
	err := c.do(ctx, http.MethodPost, "/api/conversations", map[string]any{"kind": "group", "title": title, "member_ids": memberIDs}, &out)

	return out, err
}

func (c *Client) AddMembers(ctx context.Context, conversationID int64, userIDs []int64) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/api/conversations/%d/members", conversationID), map[string]any{"user_ids": userIDs}, nil)
}

func (c *Client) Conversations(ctx context.Context) ([]Conversation, error) {
	var out struct {
		Conversations []Conversation `json:"conversations"`
	}
	err := c.do(ctx, http.MethodGet, "/api/conversations", nil, &out)

	return out.Conversations, err
}

func (c *Client) MessagesAfter(ctx context.Context, conversationID, afterSeq int64, limit int) (Page, error) {
	var out Page
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/api/conversations/%d/messages?after_seq=%d&limit=%d", conversationID, afterSeq, limit), nil, &out)

	return out, err
}

// SendHTTP sends through the REST API; duplicate reports a replayed client_msg_id.
func (c *Client) SendHTTP(ctx context.Context, conversationID int64, clientMsgID, body string) (models.Message, bool, error) {
	var out struct {
		Message   models.Message `json:"message"`
		Duplicate bool           `json:"duplicate"`
	}
	err := c.do(ctx, http.MethodPost, fmt.Sprintf("/api/conversations/%d/messages", conversationID),
		map[string]string{"client_msg_id": clientMsgID, "body": body}, &out)

	return out.Message, out.Duplicate, err
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode >= 300 {
		apiErr := &APIError{Status: res.StatusCode}
		_ = json.NewDecoder(res.Body).Decode(apiErr)
		return apiErr
	}
	if out == nil {
		return nil
	}

	return json.NewDecoder(res.Body).Decode(out)
}

// Get calls any GET endpoint and decodes its JSON.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}
