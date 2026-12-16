package proxmox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxBody = 4 << 20

type ProxmoxClient struct {
	url         string
	tokenID     string
	tokenSecret string
	httpClient  *http.Client
}

type Version struct {
	Version string `json:"version"`
	RepoID  string `json:"repoid"`
	Release string `json:"release"`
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

func (e APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.Body
	}
	return fmt.Sprintf("%s %s: HTTP %d %s", e.Method, e.Path, e.Status, msg)
}

// IsNotFound reports whether err means the requested object (VM, task, ...) doesn't exist.
// Proxmox answers a missing VM with HTTP 500 "... does not exist", not 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Status == http.StatusNotFound || strings.Contains(apiErr.Message, "does not exist")
}

type Option func(*ProxmoxClient)

func WithHTTPClient(hc *http.Client) Option {
	return func(pc *ProxmoxClient) { pc.httpClient = hc }
}

func New(url, tokenID, tokenSecret string, opts ...Option) *ProxmoxClient {
	pc := &ProxmoxClient{
		url:         strings.TrimSuffix(url, "/"),
		tokenID:     tokenID,
		tokenSecret: tokenSecret,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // self-signed PVE certs
			},
		},
	}
	for _, o := range opts {
		o(pc)
	}
	return pc
}

func (pc *ProxmoxClient) Do(ctx context.Context, req *http.Request, out any) error {
	req.Header.Set("Authorization", fmt.Sprintf("PVEAPIToken=%s=%s", pc.tokenID, pc.tokenSecret))
	req.Header.Set("Accept", "application/json")
	if req.Body != nil {
		// Without this Proxmox ignores form bodies (clone, config, start/stop parameters).
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	slog.DebugContext(ctx, "proxmox request", "method", req.Method, "url", req.URL.String())

	resp, err := pc.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}

	var env struct {
		Data    json.RawMessage   `json:"data"`
		Message string            `json:"message"`
		Errors  map[string]string `json:"errors"`
	}
	decodeErr := json.Unmarshal(raw, &env)

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {

			msg = strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		}
		return &APIError{
			Method:  req.Method,
			Path:    req.URL.Path,
			Status:  resp.StatusCode,
			Message: msg,
		}
	}
	if decodeErr != nil {
		return fmt.Errorf("%s %s: decode: %w", req.Method, req.URL.Path, decodeErr)
	}
	if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

func (pc *ProxmoxClient) Version(ctx context.Context) (*Version, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pc.url+"/version", nil)
	if err != nil {
		return nil, err
	}

	var v Version
	if err := pc.Do(ctx, req, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func PrettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("<unprintable: %v>", err)
	}
	return string(b)
}
