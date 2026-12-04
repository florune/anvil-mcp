package execops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDiagnosticsFormats(t *testing.T) {
	cwd := `D:\proj`
	cases := []struct {
		name   string
		output string
		want   []diagnostic
	}{
		{"go build", "# example.com/app\n.\\main.go:7:2: undefined: fmtx\n.\\main.go:9:5: declared and not used: x\n",
			[]diagnostic{{File: "main.go", Line: 7, Col: 2, Severity: "error", Message: "undefined: fmtx", Source: "go"},
				{File: "main.go", Line: 9, Col: 5, Severity: "error", Message: "declared and not used: x", Source: "go"}}},
		{"go test", "--- FAIL: TestLogin (0.00s)\n    login_test.go:21: got false, want true\nFAIL\nFAIL\texample.com/app\t0.012s\n",
			[]diagnostic{{File: "login_test.go", Line: 21, Severity: "error", Code: "TestLogin", Message: "got false, want true", Source: "go test"}}},
		{"tsc paren", "src/api.ts(12,5): error TS2322: Type 'string' is not assignable to type 'number'.\n",
			[]diagnostic{{File: "src/api.ts", Line: 12, Col: 5, Severity: "error", Code: "TS2322", Message: "Type 'string' is not assignable to type 'number'.", Source: "tsc"}}},
		{"tsc pretty", "src/App.vue.ts:3:10 - error TS2304: Cannot find name 'foo'.\n",
			[]diagnostic{{File: "src/App.vue.ts", Line: 3, Col: 10, Severity: "error", Code: "TS2304", Message: "Cannot find name 'foo'.", Source: "tsc"}}},
		{"msbuild", `D:\proj\Services\UserService.cs(18,13): error CS0103: The name 'usr' does not exist in the current context [D:\proj\Shop.csproj]` + "\n" +
			`D:\proj\Program.cs(5,7): warning CS0168: The variable 'e' is declared but never used [D:\proj\Shop.csproj]` + "\n",
			[]diagnostic{{File: "Services/UserService.cs", Line: 18, Col: 13, Severity: "error", Code: "CS0103", Message: "The name 'usr' does not exist in the current context", Source: "msbuild"},
				{File: "Program.cs", Line: 5, Col: 7, Severity: "warning", Code: "CS0168", Message: "The variable 'e' is declared but never used", Source: "msbuild"}}},
		{"rustc", "error[E0308]: mismatched types\n --> src/main.rs:4:18\n  |\n4 |     let x: i32 = \"a\";\n\nerror: aborting due to 1 previous error\n",
			[]diagnostic{{File: "src/main.rs", Line: 4, Col: 18, Severity: "error", Code: "E0308", Message: "mismatched types", Source: "rustc"}}},
		{"maven", "[ERROR] /D:/proj/src/main/java/App.java:[10,17] cannot find symbol\n[INFO] BUILD FAILURE\n",
			[]diagnostic{{File: "/D:/proj/src/main/java/App.java", Line: 10, Col: 17, Severity: "error", Message: "cannot find symbol", Source: "javac"}}},
		{"pytest", "tests/test_api.py:14: AssertionError\nFAILED tests/test_api.py::test_login - assert 401 == 200\n",
			[]diagnostic{{File: "tests/test_api.py", Line: 14, Severity: "error", Message: "AssertionError", Source: "pytest"},
				{File: "tests/test_api.py", Severity: "error", Code: "test_login", Message: "assert 401 == 200", Source: "pytest"}}},
		{"python traceback", "Traceback (most recent call last):\n  File \"app.py\", line 3, in <module>\n    main()\n  File \"app.py\", line 2, in main\n    1/0\nZeroDivisionError: division by zero\n",
			[]diagnostic{{File: "app.py", Line: 2, Severity: "error", Code: "ZeroDivisionError", Message: "ZeroDivisionError: division by zero", Source: "python"}}},
		{"gcc", "main.c:5:3: error: 'x' undeclared (first use in this function)\nmain.c:2:1: warning: unused include\n",
			[]diagnostic{{File: "main.c", Line: 5, Col: 3, Severity: "error", Message: "'x' undeclared (first use in this function)", Source: "gcc"},
				{File: "main.c", Line: 2, Col: 1, Severity: "warning", Message: "unused include", Source: "gcc"}}},
		{"eslint stylish", "D:\\proj\\src\\a.ts\n  3:7   error    'x' is assigned a value but never used  no-unused-vars\n  9:1   warning  Unexpected console statement            no-console\n\n2 problems\n",
			[]diagnostic{{File: "src/a.ts", Line: 3, Col: 7, Severity: "error", Code: "no-unused-vars", Message: "'x' is assigned a value but never used", Source: "eslint"},
				{File: "src/a.ts", Line: 9, Col: 1, Severity: "warning", Code: "no-console", Message: "Unexpected console statement", Source: "eslint"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseDiagnostics(c.output, cwd)
			gj, _ := json.Marshal(got)
			wj, _ := json.Marshal(c.want)
			if string(gj) != string(wj) {
				t.Fatalf("got  %s\nwant %s", gj, wj)
			}
		})
	}
}

func TestParseDiagnosticsErrorsFirstAndDedupe(t *testing.T) {
	out := "a.c:1:1: warning: w\nb.c:2:2: error: e\nb.c:2:2: error: e\n"
	got := parseDiagnostics(out, "")
	if len(got) != 2 || got[0].Severity != "error" || got[1].Severity != "warning" {
		t.Fatalf("got %+v", got)
	}
}

func TestBuildDiagnoseLiveGo(t *testing.T) {
	m, root := newExecMod(t, nil)
	proj := filepath.Join(root, "app")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(proj, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.21\n")
	write("main.go", "package main\n\nfunc main() {\n\tundefinedCall()\n}\n")

	res, _, _ := m.handleDiagnose(context.Background(), nil, diagnoseInput{Cwd: proj})
	var out diagnoseOutput
	if err := json.Unmarshal([]byte(txt(res)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Errors < 1 || out.Diagnostics[0].File != "main.go" || out.Diagnostics[0].Line != 4 || !strings.Contains(out.Diagnostics[0].Message, "undefinedCall") ||
		out.ExitCode == nil || *out.ExitCode == 0 || !strings.Contains(out.Command, "go vet") {
		t.Fatalf("diagnose: %+v", out)
	}

	// Fixed code: clean.
	write("main.go", "package main\n\nfunc main() {}\n")
	res, _, _ = m.handleDiagnose(context.Background(), nil, diagnoseInput{Cwd: proj})
	_ = json.Unmarshal([]byte(txt(res)), &out)
	if out.Errors != 0 || len(out.Hints) == 0 || !strings.Contains(out.Hints[0], "clean") {
		t.Fatalf("clean run: %+v", out)
	}

	// Failing test with go-test preset.
	write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {\n\tt.Errorf(\"boom %d\", 1)\n}\n")
	res, _, _ = m.handleDiagnose(context.Background(), nil, diagnoseInput{Cwd: proj, Preset: "go-test"})
	_ = json.Unmarshal([]byte(txt(res)), &out)
	if out.Errors != 1 || out.Diagnostics[0].Code != "TestX" || out.Diagnostics[0].Line != 6 || out.Diagnostics[0].Message != "boom 1" {
		t.Fatalf("go-test: %+v", out)
	}

	// Parse-only mode and unknown project.
	res, _, _ = m.handleDiagnose(context.Background(), nil, diagnoseInput{Output: "nothing useful here\n"})
	_ = json.Unmarshal([]byte(txt(res)), &out)
	if len(out.Diagnostics) != 0 || out.OutputTail == "" {
		t.Fatalf("parse-only fallback: %+v", out)
	}
	empty := filepath.Join(root, "empty")
	_ = os.MkdirAll(empty, 0o755)
	res, _, _ = m.handleDiagnose(context.Background(), nil, diagnoseInput{Cwd: empty})
	if !res.IsError || !strings.Contains(txt(res), "could not detect") {
		t.Fatalf("unknown project: %s", txt(res))
	}
}
