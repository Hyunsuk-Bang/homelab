package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	maxBody = 4 << 20

	IntegrationPath = "/proxy/network/integration/v1"

	ClassicPath = "/proxy/network/api/s/"
)

type UnifiClient struct {
	url        string
	apiKey     string
	httpClient *http.Client
}

type Option func(*UnifiClient)

func WithHTTPClient(hc *http.Client) Option {
	return func(uc *UnifiClient) { uc.httpClient = hc }
}

func New(url, apiKey string, opts ...Option) *UnifiClient {
	uc := &UnifiClient{
		url:    strings.TrimSuffix(url, "/"),
		apiKey: apiKey,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // self-signed gateway cert
			},
		},
	}
	for _, o := range opts {
		o(uc)
	}
	return uc
}

type APIError struct {
	Method    string
	Path      string
	Status    int
	Code      string
	Message   string
	RequestID string
	Body      string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.Body
	}
	return fmt.Sprintf("%s %s: HTTP %d %s", e.Method, e.Path, e.Status, msg)
}

func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (uc *UnifiClient) Do(ctx context.Context, req *http.Request, out any) error {
	req.Header.Set("X-API-KEY", uc.apiKey)
	req.Header.Set("Accept", "application/json")
	if req.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	slog.DebugContext(ctx, "unifi request", "method", req.Method, "url", req.URL.String())

	resp, err := uc.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &APIError{Method: req.Method, Path: req.URL.Path, Status: resp.StatusCode}
		var body struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"requestId"`
			Meta      struct {
				Msg string `json:"msg"`
			} `json:"meta"`
		}
		if json.Unmarshal(raw, &body) == nil {
			e.Code, e.Message, e.RequestID = body.Code, body.Message, body.RequestID
			if e.Message == "" {
				e.Message = body.Meta.Msg
			}
		}
		if e.Message == "" {
			e.Body = truncate(strings.TrimSpace(string(raw)), 300)
		}
		return e
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode: %w", req.Method, req.URL.Path, err)
	}
	return nil
}

func newRequest(ctx context.Context, method, url string, payload any) (*http.Request, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	return http.NewRequestWithContext(ctx, method, url, body)
}

type Info struct {
	ApplicationVersion string `json:"applicationVersion"`
}

func (uc *UnifiClient) Info(ctx context.Context) (*Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uc.url+IntegrationPath+"/info", nil)
	if err != nil {
		return nil, err
	}
	var info Info
	if err := uc.Do(ctx, req, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func PrettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("<unprintable: %v>", err)
	}
	return string(b)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
