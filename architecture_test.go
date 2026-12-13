package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProductionImportBoundaries(t *testing.T) {
	const module = "github.com/woyin/skills-manager/"
	for _, root := range []string{"internal", "web"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			positions := token.NewFileSet()
			file, err := parser.ParseFile(positions, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, spec := range file.Imports {
				importPath, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				fromRegistry := filepath.Dir(path) == filepath.Join("internal", "registry")
				if importPath == "github.com/spf13/cobra" || importPath == module+"cmd" || strings.HasPrefix(importPath, module+"cmd/") ||
					fromRegistry && importPath == module+"internal/tool" {
					t.Errorf("%s: forbidden dependency on %s", positions.Position(spec.Pos()), importPath)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
