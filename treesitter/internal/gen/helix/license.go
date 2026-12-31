package main

import (
	"os"
	"path/filepath"
	"regexp"
)

var (
	declaration = regexp.MustCompile(`(?m)^\s*"?license"?\s*[:=]\s*"([^"]+)"`)
	heading     = regexp.MustCompile(`(?m)^#+ License\s+(\S+)\s*$`)
)

// declaredLicense looks for the name of the license in package metadata.
func declaredLicense(dirs ...string) string {
	for _, dir := range dirs {
		for _, f := range []string{"package.json", "Cargo.toml", "tree-sitter.json", "README.md"} {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				continue
			}
			for _, re := range []*regexp.Regexp{declaration, heading} {
				if m := re.FindSubmatch(b); m != nil {
					return string(m[1])
				}
			}
		}
	}
	return ""
}
