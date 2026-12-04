package globx

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pat, base, rel string
		want           bool
	}{
		{"*.go", "main.go", "cmd/main.go", true},
		{"*.GO", "main.go", "cmd/main.go", true},
		{"*.go", "main.ts", "main.ts", false},
		{"src/**/*.ts", "a.ts", "src/x/y/a.ts", true},
		{"src/**/*.ts", "a.ts", "src/a.ts", true},
		{"src/**/*.ts", "a.ts", "lib/a.ts", false},
		{"**/test/*.go", "a.go", "pkg/test/a.go", true},
		{"**/test/*.go", "a.go", "test/a.go", true},
		{"src/*.ts", "a.ts", "src/x/a.ts", false},
		{`src\**\*.cs`, "A.cs", "src/ui/A.cs", true},
		{"*_test.go", "a_test.go", "x/a_test.go", true},
	}
	for _, c := range cases {
		if got := Match(c.pat, c.base, c.rel); got != c.want {
			t.Errorf("Match(%q, %q, %q) = %v, want %v", c.pat, c.base, c.rel, got, c.want)
		}
	}
	if err := Validate("[abc"); err == nil {
		t.Error("expected error for unclosed bracket")
	}
}
