// Package client provides reusable HTTP and SSE clients for API end-to-end
// tests.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const sessionCookieName = "tabclash_session"

// Client makes real HTTP requests against the API under test.
type Client struct {
	BaseURL      string
	HTTP         *http.Client
	SessionToken string
}

// New constructs a client targeting baseURL without a session cookie.
func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{},
	}
}

// WithSession returns a copy of the client that sends rawToken as the session
// cookie.
func (c *Client) WithSession(rawToken string) *Client {
	clone := *c
	clone.SessionToken = rawToken
	return &clone
}

// Response is a fully buffered HTTP response.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// JSON decodes the response body into v.
func (r *Response) JSON(v any) error {
	if err := json.Unmarshal(r.Body, v); err != nil {
		return fmt.Errorf("decode JSON response: %w (body: %s)", err, strings.TrimSpace(string(r.Body)))
	}
	return nil
}

// ErrorCode returns the contract error code when the body is an error envelope.
func (r *Response) ErrorCode() string {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.Body, &envelope); err != nil {
		return ""
	}
	return envelope.Error.Code
}

// String renders the status and body for test failure messages.
func (r *Response) String() string {
	return fmt.Sprintf("status=%d body=%s", r.StatusCode, strings.TrimSpace(string(r.Body)))
}

// Do sends one JSON HTTP request and buffers the response.
func (c *Client) Do(ctx context.Context, method, path string, body any) (*Response, error) {
	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: raw}, nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode JSON request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.SessionToken != "" {
		// #nosec G124 -- E2E requests target the local HTTP test API; the API
		// sets the real Secure, HttpOnly, and SameSite attributes on responses.
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: c.SessionToken})
	}
	return req, nil
}
