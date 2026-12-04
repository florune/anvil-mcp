package code

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodeDepsJSGoPythonCSharp(t *testing.T) {
	root := t.TempDir()
	w := func(rel, s string) { writeTestFile(t, filepath.Join(root, filepath.FromSlash(rel)), s) }

	// JS/TS project with relative, index, alias and package imports.
	w("web/package.json", `{"name":"web"}`)
	w("web/src/api/user.ts", "import { http } from '../http'\nimport type { User } from '@/types'\nimport axios from 'axios'\nexport const getUser = () => http.get('/u')\n")
	w("web/src/http/index.ts", "export const http = {}\n")
	w("web/src/types.ts", "export type User = {}\n")
	w("web/src/views/Profile.vue", "<script setup lang=\"ts\">\nimport { getUser } from '../api/user'\n</script>\n")
	w("web/src/store.js", "const api = require('./api/user')\n")
	w("web/src/other.ts", "export const z = 1\n")

	mod := newTestModule(t, root, 0)
	deps := func(path, dir string) codeDepsOutput {
		t.Helper()
		res, _, _ := mod.handleCodeDeps(context.Background(), nil, codeDepsInput{Path: filepath.Join(root, filepath.FromSlash(path)), Direction: dir})
		return decodeResult[codeDepsOutput](t, res)
	}

	out := deps("web/src/api/user.ts", "")
	if len(out.Imports) != 3 || out.Imports[0].Resolved != "src/http/index.ts" || out.Imports[1].Resolved != "src/types.ts" || !out.Imports[2].External {
		t.Fatalf("js imports: %+v", out.Imports)
	}
	var importers []string
	for _, im := range out.Importers {
		importers = append(importers, im.File)
	}
	got := strings.Join(importers, ",")
	if !strings.Contains(got, "src/views/Profile.vue") || !strings.Contains(got, "src/store.js") {
		t.Fatalf("js importers: %s", got)
	}

	// Go module: importers by package directory.
	w("svc/go.mod", "module example.com/svc\n\ngo 1.21\n")
	w("svc/internal/auth/token.go", "package auth\n\nimport \"strings\"\n\nfunc T() string { return strings.ToUpper(\"x\") }\n")
	w("svc/cmd/main.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/svc/internal/auth\"\n)\n\nfunc main() { fmt.Println(auth.T()) }\n")
	out = deps("svc/internal/auth/token.go", "both")
	if len(out.Imports) != 1 || !out.Imports[0].External || len(out.Importers) != 1 || out.Importers[0].File != "cmd/main.go" || out.Importers[0].Line != 5 {
		t.Fatalf("go deps: %+v", out)
	}
	out = deps("svc/cmd/main.go", "imports")
	if len(out.Imports) != 2 || out.Imports[1].Resolved != "internal/auth" || out.Imports[1].External {
		t.Fatalf("go imports: %+v", out.Imports)
	}

	// Python: absolute and relative imports.
	w("py/pyproject.toml", "[project]\nname='p'\n")
	w("py/app/models.py", "class User: pass\n")
	w("py/app/views.py", "from .models import User\nimport os\n")
	w("py/main.py", "from app.models import User\n")
	out = deps("py/app/models.py", "importers")
	importers = nil
	for _, im := range out.Importers {
		importers = append(importers, im.File)
	}
	if strings.Join(importers, ",") != "app/views.py,main.py" {
		t.Fatalf("python importers: %v", importers)
	}

	// C#: namespace users (approximate).
	w("cs/Shop.sln", "")
	w("cs/Services/UserService.cs", "namespace Shop.Services\n{\n    public class UserService {}\n}\n")
	w("cs/Program.cs", "using System;\nusing Shop.Services;\n\nclass P {}\n")
	w("cs/Other.cs", "using Shop.Models;\n")
	out = deps("cs/Services/UserService.cs", "")
	if !out.Approximate || len(out.Importers) != 1 || out.Importers[0].File != "Program.cs" || out.Importers[0].Line != 2 {
		t.Fatalf("csharp importers: %+v", out)
	}
}
