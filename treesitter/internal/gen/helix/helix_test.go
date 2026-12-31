package main

import (
	"slices"
	"testing"
)

func TestAddGlob(t *testing.T) {
	t.Parallel()
	var l language
	l.addGlob("*.{yml,yaml}")
	l.addGlob("**/Dockerfile")
	l.addGlob(".github/workflows/*.yml")
	l.addGlob("unmatched{brace")

	if !slices.Equal(l.exts, []string{".yml", ".yaml"}) {
		t.Errorf("exts = %v", l.exts)
	}
	if !slices.Equal(l.files, []string{"dockerfile", "unmatched{brace"}) {
		t.Errorf("files = %v", l.files)
	}
	if !slices.Equal(l.globs, []string{".github/workflows/*.yml"}) {
		t.Errorf("globs = %v", l.globs)
	}
}

func TestWordsAndTitle(t *testing.T) {
	t.Parallel()
	if got := words(`^(rb|ruby)$`); !slices.Equal(got, []string{"rb", "ruby"}) {
		t.Errorf("words = %v", got)
	}
	if got := title("c-sharp"); got != "C#" {
		t.Errorf("title(c-sharp) = %q", got)
	}
	if got := title("my_custom-lang"); got != "My Custom Lang" {
		t.Errorf("title(my_custom-lang) = %q", got)
	}
}

func TestParseTOML(t *testing.T) {
	t.Parallel()
	doc, err := parseTOML(`
[[language]]
name = "demo"
file-types = ["dm", { glob = "Demofile" }]
indent = { tab-width = 2 }
auto-format = true
`)
	if err != nil {
		t.Fatal(err)
	}
	langs, ok := doc["language"].([]any)
	if !ok || len(langs) != 1 {
		t.Fatalf("language = %#v", doc["language"])
	}
	lang := langs[0].(map[string]any)
	if lang["name"] != "demo" || lang["auto-format"] != true {
		t.Fatalf("unexpected entry: %#v", lang)
	}
	indent := lang["indent"].(map[string]any)
	if indent["tab-width"] != 2 {
		t.Fatalf("indent = %#v", indent)
	}
}
