package netops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxTimeoutSecondsCap = 60
	defaultTimeoutSec    = 15
	defaultRespBytes     = 32768
)

var allowedHTTPMethods = map[string]struct{}{
	http.MethodGet:     {},
	http.MethodPost:    {},
	http.MethodPut:     {},
	http.MethodPatch:   {},
	http.MethodDelete:  {},
	http.MethodHead:    {},
	http.MethodOptions: {},
}

type httpRequestInput struct {
	URL              string            `json:"url" jsonschema:"Target HTTP or HTTPS URL to request"`
	Method           string            `json:"method,omitempty" jsonschema:"HTTP method: GET (default), POST, PUT, PATCH, DELETE, HEAD, or OPTIONS"`
	Headers          map[string]string `json:"headers,omitempty" jsonschema:"Optional HTTP request headers"`
	Body             string            `json:"body,omitempty" jsonschema:"Optional HTTP request body string"`
	TimeoutSeconds   int               `json:"timeout_seconds,omitempty" jsonschema:"Request timeout in seconds (default from config, max 60)"`
	FollowRedirects  *bool             `json:"follow_redirects,omitempty" jsonschema:"Whether to follow 3xx redirects (defaults to true)"`
	MaxResponseBytes int               `json:"max_response_bytes,omitempty" jsonschema:"Maximum response body bytes to return (default from config, capped at max_output_bytes)"`
	SaveTo           string            `json:"save_to,omitempty" jsonschema:"Save the full response body to this file (inside allowed roots) instead of returning it; use for downloads and large responses"`
	IncludeHeaders   bool              `json:"include_headers,omitempty" jsonschema:"Also return noisy headers (Date, ETag, security policies...) that are omitted by default"`
}

type httpRequestOutput struct {
	URL         string            `json:"url"`
	FinalURL    string            `json:"final_url"`
	Method      string            `json:"method"`
	StatusCode  int               `json:"status_code"`
	Status      string            `json:"status"`
	ElapsedMs   int64             `json:"elapsed_ms"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers"`
	BodyBytes   int               `json:"body_bytes"`
	Truncated   bool              `json:"truncated"`
	Body        string            `json:"body"`
	SavedTo     string            `json:"saved_to,omitempty"`
	SavedBytes  int64             `json:"saved_bytes,omitempty"`
}

// noisyHeaders are omitted unless include_headers is set: they rarely matter
// for debugging and cost tokens on every call. Custom X- headers are kept.
var noisyHeaders = map[string]bool{
	"date": true, "vary": true, "connection": true, "keep-alive": true, "accept-ranges": true, "etag": true,
	"last-modified": true, "expires": true, "pragma": true, "age": true, "via": true, "alt-svc": true,
	"strict-transport-security": true, "content-security-policy": true, "content-security-policy-report-only": true,
	"x-content-type-options": true, "x-frame-options": true, "x-xss-protection": true, "referrer-policy": true,
	"permissions-policy": true, "report-to": true, "nel": true, "server-timing": true, "cross-origin-opener-policy": true,
	"cross-origin-resource-policy": true, "cross-origin-embedder-policy": true, "x-dns-prefetch-control": true,
}

const maxSaveBytes = 512 << 20

func (m *Module) registerHTTPRequest(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "http_request",
		Description: "Use instead of curl/Invoke-WebRequest (no quoting problems). HTTP/HTTPS requests with method, headers, body, redirect control and timeout; " +
			"JSON responses are pretty-printed and large bodies truncated, or saved to a file with save_to. By default only localhost and private-network " +
			"addresses are reachable; other hosts must be listed in net.allow_hosts. Example: {url: \"http://localhost:8080/api/health\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "HTTP Request",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(true),
		},
	}, m.handleHTTPRequest)
}

func (m *Module) handleHTTPRequest(ctx context.Context, _ *mcp.CallToolRequest, in httpRequestInput) (*mcp.CallToolResult, any, error) {
	rawURL := strings.TrimSpace(in.URL)
	if rawURL == "" {
		return mcpkit.Error("url must not be empty"), nil, nil
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return mcpkit.Error("invalid url %q: %v", rawURL, err), nil, nil
	}
	scheme := strings.ToLower(parsedURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return mcpkit.Error("unsupported URL scheme %q (only http and https are allowed)", parsedURL.Scheme), nil, nil
	}
	if parsedURL.Host == "" {
		return mcpkit.Error("url %q must include a host", rawURL), nil, nil
	}

	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = http.MethodGet
	}
	if _, ok := allowedHTTPMethods[method]; !ok {
		return mcpkit.Error("unsupported HTTP method %q (allowed: GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS)", method), nil, nil
	}

	timeoutSec := in.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = m.cfg.TimeoutSeconds
	}
	if timeoutSec <= 0 {
		timeoutSec = defaultTimeoutSec
	}
	if timeoutSec > maxTimeoutSecondsCap {
		timeoutSec = maxTimeoutSecondsCap
	}

	followRedirects := true
	if in.FollowRedirects != nil {
		followRedirects = *in.FollowRedirects
	}

	maxRespBytes := in.MaxResponseBytes
	if maxRespBytes <= 0 {
		maxRespBytes = m.cfg.MaxResponseBytes
	}
	if maxRespBytes <= 0 {
		maxRespBytes = defaultRespBytes
	}
	if maxRespBytes > m.maxOutputBytes() {
		maxRespBytes = m.maxOutputBytes()
	}

	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	var bodyReader io.Reader
	if in.Body != "" {
		bodyReader = strings.NewReader(in.Body)
	}
	policy := newHostPolicy(m.cfg.AllowHosts)
	if err := policy.check(reqCtx, parsedURL.Hostname()); err != nil {
		return mcpkit.ErrorWithHints(err.Error(), "ask the user to add the host to net.allow_hosts in config.yaml (\"*.example.com\" patterns work; \"*\" allows all)"), nil, nil
	}
	var savePath string
	if strings.TrimSpace(in.SaveTo) != "" {
		if m.guard == nil {
			return mcpkit.ErrorWithHints("save_to is unavailable"), nil, nil
		}
		p, err := m.guard.ResolveForWrite(in.SaveTo)
		if err != nil {
			return mcpkit.ErrorWithHints("invalid save_to: " + err.Error()), nil, nil
		}
		savePath = p
	}

	req, err := http.NewRequestWithContext(reqCtx, method, parsedURL.String(), bodyReader)
	if err != nil {
		return mcpkit.Error("create HTTP request: %v", err), nil, nil
	}

	hasUA := false
	for k, v := range in.Headers {
		if strings.EqualFold(k, "User-Agent") {
			hasUA = true
		}
		req.Header.Set(k, v)
	}
	if !hasUA {
		req.Header.Set("User-Agent", "anvil-mcp")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if err := policy.check(ctx, host); err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, addr)
	}
	timeout := time.Duration(timeoutSec) * time.Second
	if savePath != "" {
		// Downloads may take longer than a normal request; headers must
		// still arrive within the normal timeout.
		timeout = 10 * time.Minute
		transport.ResponseHeaderTimeout = time.Duration(timeoutSec) * time.Second
		cancel()
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		req = req.WithContext(reqCtx)
	}
	client := &http.Client{Timeout: timeout, Transport: transport}
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if !followRedirects {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		return policy.check(r.Context(), r.URL.Hostname())
	}

	start := time.Now()
	resp, err := client.Do(req)
	elapsedMs := time.Since(start).Milliseconds()
	if err != nil {
		var blocked *blockedError
		if errors.As(err, &blocked) {
			return mcpkit.ErrorWithHints(fmt.Sprintf("HTTP %s %s: %v", method, parsedURL.String(), blocked),
				"a redirect or DNS answer pointed to a host outside net.allow_hosts"), nil, nil
		}
		return mcpkit.ErrorWithHints(fmt.Sprintf("HTTP %s %s failed after %dms: %v", method, parsedURL.String(), elapsedMs, err),
			"check that the server is running (port_inspect shows what listens on a port)"), nil, nil
	}
	defer resp.Body.Close()

	flatHeaders := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if in.IncludeHeaders || !noisyHeaders[strings.ToLower(k)] {
			flatHeaders[k] = strings.Join(vals, ", ")
		}
	}
	finalURL := parsedURL.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	if savePath != "" {
		n, err := saveBody(savePath, resp.Body)
		if err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("save response to %s: %v", savePath, err)), nil, nil
		}
		out := httpRequestOutput{URL: parsedURL.String(), FinalURL: finalURL, Method: method, StatusCode: resp.StatusCode, Status: resp.Status,
			ElapsedMs: time.Since(start).Milliseconds(), ContentType: resp.Header.Get("Content-Type"), Headers: flatHeaders, SavedTo: savePath, SavedBytes: n}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
	}

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxRespBytes)+1))
	if err != nil {
		return mcpkit.Error("read response body: %v", err), nil, nil
	}

	truncated := len(rawBody) > maxRespBytes
	bodyBytes := len(rawBody)
	if truncated {
		bodyBytes = maxRespBytes
	}

	contentType := resp.Header.Get("Content-Type")
	bodyText := formatResponseBody(rawBody, contentType, maxRespBytes, truncated)

	out := httpRequestOutput{
		URL:         parsedURL.String(),
		FinalURL:    finalURL,
		Method:      method,
		StatusCode:  resp.StatusCode,
		Status:      resp.Status,
		ElapsedMs:   elapsedMs,
		ContentType: contentType,
		Headers:     flatHeaders,
		BodyBytes:   bodyBytes,
		Truncated:   truncated,
		Body:        bodyText,
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func formatResponseBody(raw []byte, contentType string, maxRespBytes int, truncated bool) string {
	if len(raw) == 0 {
		return ""
	}
	sample := raw
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return fmt.Sprintf("[binary response body: %d+ bytes, content-type=%s]", len(raw), contentType)
	}

	if !truncated {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, trimmed, "", "  "); err == nil && pretty.Len() <= maxRespBytes {
				return pretty.String()
			}
		}
		return string(raw)
	}

	return mcpkit.TruncateEllipsis(string(raw), maxRespBytes)
}

// saveBody streams a response body to path atomically, up to maxSaveBytes.
func saveBody(path string, body io.Reader) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".anvil-download-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	n, err := io.Copy(tmp, io.LimitReader(body, maxSaveBytes+1))
	if err == nil && n > maxSaveBytes {
		err = fmt.Errorf("response is larger than %d bytes", int64(maxSaveBytes))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmpPath, path)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return n, nil
}
