package netops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"
)

func TestHostPolicy(t *testing.T) {
	ctx := context.Background()
	p := newHostPolicy(nil)
	for _, h := range []string{"127.0.0.1", "::1", "10.1.2.3", "192.168.1.100", "172.16.0.9", "fe80::1", "localhost", "api.localhost"} {
		if err := p.check(ctx, h); err != nil {
			t.Errorf("%s should be allowed: %v", h, err)
		}
	}
	for _, h := range []string{"8.8.8.8", "93.184.216.34", "2606:4700::1111"} {
		if err := p.check(ctx, h); err == nil {
			t.Errorf("%s should be blocked by default", h)
		}
	}
	p = newHostPolicy([]string{"*.example.com", "8.8.8.8"})
	if p.check(ctx, "api.example.com") != nil || p.check(ctx, "8.8.8.8") != nil {
		t.Error("allow_hosts patterns not honoured")
	}
	if p.check(ctx, "1.1.1.1") == nil {
		t.Error("unlisted public IP must stay blocked")
	}
	if newHostPolicy([]string{"*"}).check(ctx, "1.1.1.1") != nil {
		t.Error(`"*" must allow every host`)
	}
}

func TestHTTPRequestPolicyRedirectAndSaveTo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/escape":
			http.Redirect(w, r, "http://93.184.216.34/", http.StatusFound)
		case "/file":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Date", "Mon, 01 Jan 2026 00:00:00 GMT")
			w.Header().Set("X-Custom", "kept")
			_, _ = w.Write([]byte(strings.Repeat("0123456789", 10000)))
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	g, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	m := New(cfg.Net, cfg.Security, g)
	ctx := context.Background()

	res, _, _ := m.handleHTTPRequest(ctx, nil, httpRequestInput{URL: "http://8.8.8.8/"})
	if !res.IsError || !strings.Contains(resultText(t, res), "net.allow_hosts") {
		t.Fatalf("public host must be blocked with a hint: %s", resultText(t, res))
	}
	res, _, _ = m.handleHTTPRequest(ctx, nil, httpRequestInput{URL: srv.URL + "/escape"})
	if !res.IsError || !strings.Contains(resultText(t, res), "not allowed") {
		t.Fatalf("redirect to a public host must be blocked: %s", resultText(t, res))
	}

	res, _, _ = m.handleHTTPRequest(ctx, nil, httpRequestInput{URL: srv.URL + "/file", SaveTo: "downloads/data.bin"})
	out := decodeResult[httpRequestOutput](t, res)
	data, err := os.ReadFile(filepath.Join(root, "downloads", "data.bin"))
	if err != nil || len(data) != 100000 || out.SavedBytes != 100000 || out.Body != "" {
		t.Fatalf("save_to: %+v (read err %v, %d bytes)", out, err, len(data))
	}
	if out.Headers["X-Custom"] != "kept" || out.Headers["Date"] != "" {
		t.Errorf("header filtering: %+v", out.Headers)
	}
	res, _, _ = m.handleHTTPRequest(ctx, nil, httpRequestInput{URL: srv.URL + "/file", SaveTo: filepath.Join(os.TempDir(), "outside.bin")})
	if !res.IsError {
		t.Error("save_to outside allowed roots must fail")
	}
}
