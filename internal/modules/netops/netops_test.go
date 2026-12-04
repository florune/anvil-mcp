package netops

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/florune/anvil-mcp/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestModule() *Module {
	cfg := config.Default()
	return New(cfg.Net, cfg.Security, nil)
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func decodeResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	var out T
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal result JSON failed: %v\nraw:\n%s", err, resultText(t, res))
	}
	return out
}

func boolPtr(v bool) *bool { return &v }

func TestModuleRegisterMCPTools(t *testing.T) {
	mod := newTestModule()
	if mod.Name() != "net" {
		t.Fatalf("Name() = %q, want net", mod.Name())
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	if err := mod.Register(srv); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "0.0.1"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "http_request" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected http_request tool to be registered")
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestHTTPRequestFeatures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","items":[1,2]}`))
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("X-Got-Token", r.Header.Get("X-Token"))
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(r.Method + ":" + string(body)))
		case "/redir":
			http.Redirect(w, r, "/json", http.StatusFound)
		case "/large":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(strings.Repeat("中文响应内容🔥", 100)))
		case "/slow":
			time.Sleep(1500 * time.Millisecond)
			_, _ = w.Write([]byte("late"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mod := newTestModule()

	// 1. GET JSON auto-prettifies response body.
	resJSON, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL: srv.URL + "/json",
	})
	outJSON := decodeResult[httpRequestOutput](t, resJSON)
	if outJSON.StatusCode != 200 || outJSON.Truncated || !strings.Contains(outJSON.Body, "\n  \"status\": \"ok\"") {
		t.Errorf("GET /json unexpected: %+v", outJSON)
	}

	// 2. POST with custom headers & body.
	resPost, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL:     srv.URL + "/echo",
		Method:  "post",
		Headers: map[string]string{"X-Token": "abc123"},
		Body:    "hello-world",
	})
	outPost := decodeResult[httpRequestOutput](t, resPost)
	if outPost.StatusCode != 200 || outPost.Method != "POST" || outPost.Body != "POST:hello-world" || outPost.Headers["X-Got-Token"] != "abc123" {
		t.Errorf("POST /echo unexpected: %+v", outPost)
	}

	// 3. Redirect follow=true (default) vs follow=false.
	resFollow, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL: srv.URL + "/redir",
	})
	outFollow := decodeResult[httpRequestOutput](t, resFollow)
	if outFollow.StatusCode != 200 || !strings.HasSuffix(outFollow.FinalURL, "/json") {
		t.Errorf("redirect follow=true unexpected: %+v", outFollow)
	}

	resNoFollow, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL:             srv.URL + "/redir",
		FollowRedirects: boolPtr(false),
	})
	outNoFollow := decodeResult[httpRequestOutput](t, resNoFollow)
	if outNoFollow.StatusCode != http.StatusFound {
		t.Errorf("redirect follow=false status = %d, want 302", outNoFollow.StatusCode)
	}

	// 4. UTF-8 safe response truncation.
	resTrunc, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL:              srv.URL + "/large",
		MaxResponseBytes: 120,
	})
	outTrunc := decodeResult[httpRequestOutput](t, resTrunc)
	if !outTrunc.Truncated || len(outTrunc.Body) > 120 || !utf8.ValidString(outTrunc.Body) {
		t.Errorf("UTF-8 truncation unexpected: truncated=%v len=%d valid=%v", outTrunc.Truncated, len(outTrunc.Body), utf8.ValidString(outTrunc.Body))
	}

	// 5. Timeout triggers clean tool error.
	resTimeout, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{
		URL:            srv.URL + "/slow",
		TimeoutSeconds: 1,
	})
	if !resTimeout.IsError {
		t.Errorf("expected timeout error, got: %s", resultText(t, resTimeout))
	}

	// 6. Invalid schemes and disallowed methods rejected.
	for _, badURL := range []string{"file:///etc/passwd", "ftp://example.com", "javascript:alert(1)", ""} {
		if res, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{URL: badURL}); !res.IsError {
			t.Errorf("expected invalid URL %q to be rejected", badURL)
		}
	}
	if res, _, _ := mod.handleHTTPRequest(context.Background(), nil, httpRequestInput{URL: srv.URL + "/json", Method: "TRACE"}); !res.IsError {
		t.Error("expected TRACE method to be rejected")
	}
}
