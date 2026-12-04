package netops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
}

func (m *Module) registerHTTPRequest(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "http_request",
		Description: "Prefer this over PowerShell curl or Invoke-WebRequest for API debugging and health probes to avoid shell quoting issues. " +
			"Supports HTTP/HTTPS requests with custom methods, headers, body, redirect control, timeout, auto-prettified JSON bodies, and safe response truncation.",
		Annotations: mcpkit.NetworkAnnotations("HTTP Request"),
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

	client := &http.Client{
		Timeout: time.Duration(timeoutSec) * time.Second,
	}
	if !followRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}

	start := time.Now()
	resp, err := client.Do(req)
	elapsedMs := time.Since(start).Milliseconds()
	if err != nil {
		return mcpkit.Error("HTTP %s %s failed after %dms: %v", method, parsedURL.String(), elapsedMs, err), nil, nil
	}
	defer resp.Body.Close()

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

	flatHeaders := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		flatHeaders[k] = strings.Join(vals, ", ")
	}

	finalURL := parsedURL.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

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
