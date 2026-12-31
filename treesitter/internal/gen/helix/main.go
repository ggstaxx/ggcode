// Command helix brings the languages of the Helix editor to package
// treesitter: it generates parsers from the grammars that Helix names in
// languages.toml, copies its queries, and writes the catalog helix.go.
//
//	helix -lrgen COMMAND [-work DIR] DIR of package treesitter
//
// Grammars and queries are identified by git commits, so that every run gives
// the same result. It needs git, and clang for the scanners.
package main

import (
	"bytes"
	"cmp"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp/syntax"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	helixGit = "https://github.com/helix-editor/helix"
	helixRev = "ffcec2edeb996a0169ca50e5d3e707cf1a1fb4b4"
)

// patches fix scanners that read outside of their arrays or lose their state.
//
//go:embed patches
var patches embed.FS

type language struct {
	name, grammar      string
	pkg                string // import path below internal
	dir                string // with queries, below the query directory
	comment            string
	tab                int
	aliases            []string
	exts, files, globs []string
	shebangs           []string
	internal           bool
}

type generator struct {
	lrgen, clang, work, out string
	sources                 map[string]source
}

func main() {
	g := &generator{}
	flag.StringVar(&g.lrgen, "lrgen", "lrgen", "`command` that generates a parser")
	flag.StringVar(&g.clang, "clang", "clang", "`command` that parses scanners")
	flag.StringVar(&g.work, "work", "", "`directory` for downloads, which is kept")
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	g.out = flag.Arg(0)
	if err := g.run(); err != nil {
		fmt.Fprintln(os.Stderr, "helix:", err)
		os.Exit(1)
	}
}

func (g *generator) run() error {
	if g.work == "" {
		dir, err := os.MkdirTemp("", "helix")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		g.work = dir
	}
	if err := g.fetch(g.path(helixRev), source{git: helixGit, rev: helixRev}); err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(g.path(helixRev), "languages.toml"))
	if err != nil {
		return err
	}
	doc, err := parseTOML(string(src))
	if err != nil {
		return err
	}
	g.sources = map[string]source{}
	for _, v := range doc["grammar"].([]any) {
		t := v.(map[string]any)
		s := t["source"].(map[string]any)
		str := func(key string) string { v, _ := s[key].(string); return v }
		name := t["name"].(string)
		g.sources[name] = source{git: str("git"), rev: str("rev"), sub: str("subpath")}
		if r, ok := replaced[name]; ok {
			g.sources[name] = r
		}
	}
	langs, skipped := g.languages(doc["language"].([]any))
	for _, s := range skipped {
		fmt.Println("skipped", s)
	}
	if err := g.parsers(langs); err != nil {
		return err
	}
	if err := g.queries(langs); err != nil {
		return err
	}
	return g.catalog(langs)
}

func (g *generator) path(rev string) string { return filepath.Join(g.work, rev) }

// languages selects the languages that can be supported.
func (g *generator) languages(list []any) (langs []*language, skipped []string) {
	for _, v := range list {
		t := v.(map[string]any)
		l := &language{name: t["name"].(string)}
		if known[l.name] {
			continue
		}
		l.grammar, _ = t["grammar"].(string)
		l.grammar = cmp.Or(l.grammar, l.name)
		skip := func(reason string) { skipped = append(skipped, l.name+": "+reason) }
		if r := excluded[l.grammar]; r != "" {
			skip(r)
			continue
		}
		s, ok := g.sources[l.grammar]
		if !ok {
			skip("Helix has no grammar")
			continue
		}
		l.dir = "helix/" + l.name
		if s.queries != "" {
			l.dir = l.name
		} else if _, err := os.Stat(g.query(l.name, "highlights.scm")); err != nil {
			skip("Helix has no highlights")
			continue
		}
		l.pkg = "helix/" + packageName(l.grammar)
		if p := builtin[l.grammar]; p != "" {
			l.pkg = "grammars/" + p
		}

		for _, key := range []string{"comment-token", "comment-tokens"} {
			c := t[key]
			if list, ok := c.([]any); ok && len(list) > 0 {
				c = list[0]
			}
			if s, ok := c.(string); ok && l.comment == "" {
				l.comment = strings.TrimSpace(s) + " "
			}
		}
		if indent, ok := t["indent"].(map[string]any); ok {
			l.tab, _ = indent["tab-width"].(int)
		}
		l.aliases = []string{strings.ToLower(l.name)}
		if s, ok := t["injection-regex"].(string); ok {
			l.aliases = append(l.aliases, words(s)...)
		}
		for _, f := range items(t["file-types"]) {
			switch f := f.(type) {
			case string:
				l.exts = append(l.exts, "."+strings.ToLower(f))
			case map[string]any:
				l.addGlob(f["glob"].(string))
			}
		}
		for _, s := range items(t["shebangs"]) {
			l.shebangs = append(l.shebangs, strings.ToLower(s.(string)))
		}
		l.internal = len(l.exts)+len(l.files)+len(l.globs)+len(l.shebangs) == 0 && l.name != "regex"
		for _, s := range []*[]string{&l.aliases, &l.exts, &l.files, &l.globs, &l.shebangs} {
			*s = unique(*s)
		}
		langs = append(langs, l)
	}
	return langs, skipped
}

func items(v any) []any { l, _ := v.([]any); return l }

// unique removes all but the first of equal strings.
func unique(s []string) []string {
	var out []string
	for _, x := range s {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func packageName(grammar string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(grammar)) + "lang"
}

// addGlob adds a pattern for paths in the simplest form there is for it.
func (l *language) addGlob(glob string) {
	if i := strings.IndexByte(glob, '{'); i >= 0 {
		if n := strings.IndexByte(glob[i:], '}'); n >= 0 {
			for s := range strings.SplitSeq(glob[i+1:i+n], ",") {
				l.addGlob(glob[:i] + s + glob[i+n+1:])
			}
			return
		}
	}
	glob = strings.TrimPrefix(strings.ToLower(glob), "**/")
	switch ext, ok := strings.CutPrefix(glob, "*."); {
	case ok && !strings.ContainsAny(ext, "*?[/"):
		l.exts = append(l.exts, "."+ext)
	case !strings.ContainsAny(glob, "*?[/"):
		l.files = append(l.files, glob)
	default:
		l.globs = append(l.globs, glob)
	}
}

// words lists what a regular expression matches if that is a few strings.
func words(expr string) []string {
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil
	}
	const limit = 32
	var expand func(re *syntax.Regexp) []string
	expand = func(re *syntax.Regexp) []string {
		switch re.Op {
		case syntax.OpLiteral:
			return []string{string(re.Rune)}
		case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText:
			return []string{""}
		case syntax.OpCharClass:
			var out []string
			for i := 0; i < len(re.Rune); i += 2 {
				for c := re.Rune[i]; c <= re.Rune[i+1] && len(out) <= limit; c++ {
					out = append(out, string(c))
				}
			}
			return out
		case syntax.OpCapture:
			return expand(re.Sub[0])
		case syntax.OpQuest:
			return append(expand(re.Sub[0]), "")
		case syntax.OpAlternate:
			var out []string
			for _, s := range re.Sub {
				out = append(out, expand(s)...)
			}
			return out
		case syntax.OpConcat:
			out := []string{""}
			for _, s := range re.Sub {
				var next []string
				for _, a := range out {
					for _, b := range expand(s) {
						next = append(next, a+b)
					}
				}
				if out = next; len(out) > limit {
					return nil
				}
			}
			return out
		}
		return nil
	}
	var out []string
	for _, w := range expand(re) {
		if w != "" {
			out = append(out, strings.ToLower(w))
		}
	}
	return out
}

// fetch makes dir a checkout of a commit.
func (g *generator) fetch(dir string, s source) error {
	if _, err := os.Stat(filepath.Join(dir, ".complete")); err == nil {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "core.symlinks=false", "-c", "core.autocrlf=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %s: %w", s.git, s.rev, bytes.TrimSpace(out), err)
		}
		return nil
	}
	if err := git("init", "-q"); err != nil {
		return err
	}
	err := errors.ErrUnsupported
	for try := range 5 {
		time.Sleep(time.Duration(try*try) * 2 * time.Second) // servers have bad moments
		if err = git("fetch", "-q", "--depth", "1", "--no-tags", s.git, s.rev); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	if err := git("checkout", "-q", "FETCH_HEAD"); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ".complete"), nil, 0o644)
}

// parsers generates a package for each grammar.
func (g *generator) parsers(langs []*language) error {
	root := filepath.Join(g.out, "internal", "helix")
	revs := map[string]source{}
	names := map[string]bool{}
	for _, l := range langs {
		if s := g.sources[l.grammar]; builtin[l.grammar] == "" || s.queries != "" {
			names[l.grammar] = true
			revs[s.rev] = s
		}
	}
	var fetches []func() error
	for rev, s := range revs {
		fetches = append(fetches, func() error { return g.fetch(g.path(rev), s) })
	}
	if err := parallel(12, fetches); err != nil {
		return err
	}
	for name := range names {
		if err := g.patch(name); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	var jobs []func() error
	for name := range names {
		jobs = append(jobs, func() error {
			if err := g.parser(name, filepath.Join(root, packageName(name))); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			return nil
		})
	}
	return parallel(runtime.NumCPU(), jobs)
}

// parallel runs jobs, up to n at once.
func parallel(n int, jobs []func() error) error {
	errs := make([]error, len(jobs))
	slots := make(chan struct{}, n)
	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Go(func() {
			slots <- struct{}{}
			errs[i] = job()
			<-slots
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (g *generator) patch(name string) error {
	p, err := patches.ReadFile("patches/" + name + ".patch")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	dir := g.path(g.sources[name].rev)
	mark := filepath.Join(dir, ".patched")
	if _, err := os.Stat(mark); err == nil {
		return nil
	}
	cmd := exec.Command("git", "-C", dir, "apply", "--whitespace=nowarn")
	cmd.Stdin = bytes.NewReader(p)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s.patch: %s: %w", name, out, err)
	}
	return os.WriteFile(mark, nil, 0o644)
}

func (g *generator) parser(name, out string) error {
	s := g.sources[name]
	repo := g.path(s.rev)
	src := filepath.Join(repo, s.sub, "src")
	grammar, err := os.ReadFile(filepath.Join(src, "grammar.json"))
	if err != nil {
		return err
	}
	args := []string{"-o", out, "-clang", g.clang}
	scanner := filepath.Join(src, "scanner.c")
	if _, err := os.Stat(scanner); err == nil && !bytes.Contains(grammar, []byte(`"externals": []`)) {
		args = append(args, "-scanner", scanner)
	}
	cmd := exec.Command(g.lrgen, append(args, filepath.Join(src, "grammar.json"))...)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w", bytes.TrimSpace(msg), err)
	}
	return g.license(s, out)
}

// license copies the license of a grammar. A few repositories only declare
// one.
func (g *generator) license(s source, out string) error {
	repo := g.path(s.rev)
	var text []byte
	for _, dir := range unique([]string{filepath.Join(repo, s.sub), repo, filepath.Join(repo, "LICENSES")}) {
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			name := strings.ToUpper(f.Name())
			if f.IsDir() || !strings.HasPrefix(name, "LICEN") && !strings.HasPrefix(name, "UNLICENSE") && !strings.HasPrefix(name, "COPYING") && filepath.Base(dir) != "LICENSES" {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if err != nil {
				return err
			}
			if len(text) > 0 {
				text = append(text, "\n---\n\n"...)
			}
			text = append(text, b...)
		}
		if len(text) > 0 {
			break
		}
	}
	if len(text) == 0 {
		id := declaredLicense(filepath.Join(repo, s.sub), repo)
		if id == "" {
			return errors.New("no license")
		}
		text = fmt.Appendf(nil, "%s declares the %s license, but has no license file.\n", s.git, id)
	}
	return os.WriteFile(filepath.Join(out, "LICENSE"), text, 0o644)
}

// query is the path of a query in Helix.
func (g *generator) query(lang, file string) string {
	return filepath.Join(g.path(helixRev), "runtime", "queries", lang, file)
}

// queries copies the queries of the languages, and of those they inherit from.
func (g *generator) queries(langs []*language) error {
	root := filepath.Join(g.out, "queries")
	if err := os.RemoveAll(filepath.Join(root, "helix")); err != nil {
		return err
	}
	done := map[string]bool{}
	var add func(lang string) error
	add = func(lang string) error {
		if done[lang] {
			return nil
		}
		done[lang] = true
		for _, file := range []string{"highlights.scm", "injections.scm"} {
			b, err := os.ReadFile(g.query(lang, file))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			if err := write(filepath.Join(root, "helix", lang, file), b); err != nil {
				return err
			}
			for line := range strings.Lines(string(b)) {
				if _, list, ok := strings.Cut(line, "; inherits:"); ok {
					for l := range strings.SplitSeq(list, ",") {
						if err := add(strings.TrimSpace(l)); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	for _, l := range langs {
		s := g.sources[l.grammar]
		if s.queries == "" {
			if err := add(l.name); err != nil {
				return err
			}
			continue
		}
		dir := filepath.Join(root, l.dir)
		for _, file := range []string{"highlights.scm", "injections.scm"} {
			b, err := os.ReadFile(filepath.Join(g.path(s.rev), s.queries, file))
			if err != nil {
				return err
			}
			if err := write(filepath.Join(dir, file), b); err != nil {
				return err
			}
		}
		if err := g.license(s, dir); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(filepath.Join(g.path(helixRev), "LICENSE"))
	if err != nil {
		return err
	}
	note := fmt.Sprintf("The queries in this directory are unchanged files from runtime/queries of\n%s\nat commit %s.\nThey are under the Mozilla Public License 2.0; see LICENSE.\n", helixGit, helixRev)
	return errors.Join(write(filepath.Join(root, "helix", "LICENSE"), b), write(filepath.Join(root, "helix", "README"), []byte(note)))
}

func write(name string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, data, 0o644)
}

// catalog writes helix.go.
func (g *generator) catalog(langs []*language) error {
	var b, loads strings.Builder
	b.WriteString("// Code generated by internal/gen/helix. DO NOT EDIT.\n\npackage treesitter\n\nimport (\n\"github.com/ggstaxx/ggcode/syntax\"\n")
	var pkgs []string
	for _, l := range langs {
		pkgs = append(pkgs, l.pkg)
	}
	slices.Sort(pkgs)
	for _, p := range slices.Compact(pkgs) {
		fmt.Fprintf(&b, "\"github.com/ggstaxx/ggcode/treesitter/internal/%s\"\n", p)
	}
	b.WriteString(")\n\n// helixCatalog holds the languages that come from the Helix editor.\nvar helixCatalog = [...]LanguageConfig{\n")
	for i, l := range langs {
		fmt.Fprintf(&b, "{\nID: langCount + %d,\nKey: %q,\nInfo: syntax.LanguageInfo{ID: %q, Name: %q},\n", i, l.name, l.name, title(l.name))
		str := func(name, v string) {
			if v != "" {
				fmt.Fprintf(&b, "%s: %q,\n", name, v)
			}
		}
		list := func(name string, v []string) {
			if len(v) > 0 {
				fmt.Fprintf(&b, "%s: %#v,\n", name, v)
			}
		}
		str("Comment", l.comment)
		if l.tab > 0 {
			fmt.Fprintf(&b, "TabSize: %d,\n", l.tab)
		}
		list("Aliases", l.aliases)
		list("Extensions", l.exts)
		list("Filenames", l.files)
		list("Globs", l.globs)
		list("Shebangs", l.shebangs)
		if l.internal {
			b.WriteString("InternalOnly: true,\n")
		}
		str("queries", l.dir)
		b.WriteString("},\n")
		fmt.Fprintf(&loads, "{load: %s.Language},\n", filepath.Base(l.pkg))
	}
	fmt.Fprintf(&b, "}\n\n// helixGrammars holds the parsers of the languages in helixCatalog.\nvar helixGrammars = [...]*grammar{\n%s}\n", loads.String())
	code, err := format.Source([]byte(b.String()))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(g.out, "helix.go"), code, 0o644)
}
