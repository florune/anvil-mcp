//go:build cgo

package syntax

import (
	"strings"
	"testing"
)

type outlineCase struct {
	lang string
	src  string
	want string // declLines joined by \n
}

var outlineCases = []outlineCase{
	{"csharp", `using System;

namespace Demo
{
    /// <summary>Manages addons.</summary>
    public static class AddonManagerDialog
    {
        public static async Task ShowAsync(XamlRoot xamlRoot, IAddonPackService addonPackService,
            ILogger logger)
        {
            await Task.Delay(1);
        }

        internal static string GetActionType(AddonEntry entry)
        {
            return entry.Kind;
        }

        [Obsolete]
        private static Border BuildAddonRow(AddonEntry entry,
            Action onChanged)
        {
            return new Border();
        }

        private static SolidColorBrush Brush(string key) =>
            (SolidColorBrush)Application.Current.Resources[key];

        public int Count { get; set; }
    }
}
`, `namespace Demo 3-31
  class AddonManagerDialog 6-30
    method ShowAsync 8-12
    method GetActionType 14-17
    method BuildAddonRow 19-24
    method Brush 26-27
    property Count 29-29`},
	{"java", `package a;

public class UserService
{
    public UserService(Repo repo)
    {
        this.repo = repo;
    }

    public User find(
        long id)
    {
        return repo.get(id);
    }

    interface Repo { User get(long id); }
}
`, `class UserService 3-17
  constructor UserService 5-8
  method find 10-14
  interface Repo 16-16
    method get 16-16`},
	{"typescript", `export interface User { id: number }

export class Api {
  private base = "/api";

  async login(name: string,
              pwd: string): Promise<User> {
    return fetch(this.base);
  }
}

export const formatUser = (u: User): string => {
  return String(u.id);
};

function helper() {}
`, `interface User 1-1
class Api 3-10
  method login 6-9
func formatUser 12-14
func helper 16-16`},
	{"tsx", `export default function App() {
  return <div className="x">hi</div>;
}

const Item = ({ name }: { name: string }) => <li>{name}</li>;
`, `func App 1-3
func Item 5-5`},
	{"javascript", `class Store {
  get(key) { return this.m[key]; }
}
module.exports.load = function () {};
const save = async (k, v) => { await db.put(k, v); };
`, `class Store 1-3
  method get 2-2
func save 5-5`},
	{"python", `import os

class Repo:
    """Data access."""

    def get(self, id):
        return id

    @property
    def size(self):
        return 0


def main(argv=None):
    return 0
`, `class Repo 3-11
  method get 6-7
  method size 10-11
func main 14-15`},
	{"rust", `pub struct Server {
    port: u16,
}

impl Server {
    pub fn new(port: u16) -> Self {
        Server { port }
    }
}

pub trait Handler {
    fn handle(&self);
}

fn main() {}
`, `struct Server 1-3
impl Server 5-9
  method new 6-8
trait Handler 11-13
  method handle 12-12
func main 15-15`},
	{"c", `#include <stdio.h>

struct point { int x; int y; };

int add(int a, int b);

static int add(int a, int b)
{
    return a + b;
}
`, `struct point 3-3
func add 5-5
func add 7-10`},
	{"cpp", `namespace net {
class Client {
public:
    void connect(const std::string& host,
                 int port);
};

void Client::connect(const std::string& host, int port)
{
}
}
`, `namespace net 1-11
  class Client 2-6
    method connect 4-5
  func Client::connect 8-10`},
	{"php", `<?php
namespace App;

class UserController
{
    public function show(int $id)
    {
        return $id;
    }

    private function hidden() {}
}

function helper() {}
`, `namespace App 2-2
class UserController 4-12
  method show 6-9
  method hidden 11-11
func helper 14-14`},
}

func TestTreeSitterOutlines(t *testing.T) {
	for _, c := range outlineCases {
		t.Run(c.lang, func(t *testing.T) {
			ds, err := Outline(c.lang, []byte(c.src))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(declLines(ds, 0), "\n")
			if got != c.want {
				t.Fatalf("outline:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

func TestDetailsSignatureDocExported(t *testing.T) {
	ds, _ := Outline("csharp", []byte(outlineCases[0].src))
	cls := ds[0].Children[0]
	if cls.Doc != "Manages addons." || !cls.Exported {
		t.Errorf("class doc/exported: %+v", cls)
	}
	show := cls.Children[0]
	if show.Signature != "public static async Task ShowAsync(XamlRoot xamlRoot, IAddonPackService addonPackService, ILogger logger)" {
		t.Errorf("signature: %q", show.Signature)
	}
	build := cls.Children[2]
	if strings.Contains(build.Signature, "Obsolete") || build.Exported {
		t.Errorf("attributes should be dropped from signature and private is not exported: %+v", build)
	}
	py, _ := Outline("python", []byte(outlineCases[5].src))
	if py[0].Doc != "Data access." {
		t.Errorf("python docstring: %q", py[0].Doc)
	}
	tsd, _ := Outline("typescript", []byte(outlineCases[2].src))
	if !tsd[1].Exported || tsd[3].Exported || tsd[1].Children[0].Signature != "async login(name: string, pwd: string): Promise<User>" {
		t.Errorf("ts exported/signature: %+v", tsd)
	}
}

func TestVueOutline(t *testing.T) {
	src := "<template>\n  <div>{{ msg }}</div>\n</template>\n\n<script setup lang=\"ts\">\nimport { ref } from 'vue'\nconst msg = ref('hi')\nfunction onClick(e: MouseEvent) {\n  console.log(e)\n}\n</script>\n"
	ds, err := Outline("vue", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(declLines(ds, 0), "\n"); got != "func onClick 8-10" {
		t.Fatalf("vue outline: %s", got)
	}
	hits, _ := FindSymbol("vue", []byte(src), "msg", false)
	if len(hits) != 1 || hits[0].Line != 7 {
		t.Errorf("vue symbols (template text is not script): %+v", hits)
	}
}

func TestFindSymbolIgnoresCommentsAndStrings(t *testing.T) {
	src := `// login is called by the page
class Auth {
    login(user) {
        const msg = "login failed";
        return this.check(user);
    }
    check(user) { return login(user); }
}
function login(u) { return u; }
`
	hits, err := FindSymbol("javascript", []byte(src), "login", false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, itoa(h.Line)+":"+h.Kind+":"+h.In)
	}
	want := "3:def:|7:ref:method check|9:def:"
	if strings.Join(got, "|") != want {
		t.Fatalf("hits: %s\nwant: %s", strings.Join(got, "|"), want)
	}
}

func TestFindSymbolCSharpAndCpp(t *testing.T) {
	hits, _ := FindSymbol("csharp", []byte(outlineCases[0].src), "GetActionType", false)
	if len(hits) != 1 || hits[0].Kind != "def" || hits[0].Line != 14 {
		t.Errorf("csharp def: %+v", hits)
	}
	hits, _ = FindSymbol("cpp", []byte(outlineCases[8].src), "connect", false)
	var kinds []string
	for _, h := range hits {
		kinds = append(kinds, itoa(h.Line)+h.Kind)
	}
	if strings.Join(kinds, ",") != "4def,8def" {
		t.Errorf("cpp declaration + out-of-line definition: %v", kinds)
	}
}

func TestOutlineSurvivesSyntaxErrors(t *testing.T) {
	src := "class A {\n  void f( {\n}\nclass B { void g() {} }\n"
	if _, err := Outline("java", []byte(src)); err != nil {
		t.Fatalf("broken code must still produce an outline: %v", err)
	}
}
