package codemap

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/hashutil"
	"git.sharegap.net/cascadia/drydock/internal/symbols"
)

const (
	MaxSnapshotFileBytes = maxSourceBytes
	MaxSnapshotFiles     = 4096
	MaxSnapshotBytes     = 32 << 20
	maxSnapshotEdges     = 65536
)

type snapshotReader interface {
	ReadFile(context.Context, string) ([]byte, error)
}

type SnapshotFile struct {
	Path, Language string
	Symbols        []symbols.Symbol
}

type SnapshotGraph struct {
	Files        map[string]SnapshotFile
	Uses, UsedBy map[string][]string
	Incomplete   bool
}

var identifier = regexp.MustCompile(`[\pL_][\pL\pN_]*`)

// IndexSnapshot uses one bounded lexical pass after extracting declarations.
// Cross-file references require a known name. Local declarations shadow other
// files' declarations of the same name, as in the Git map's lexical fallback.
func IndexSnapshot(ctx context.Context, source snapshotReader, files []SnapshotFile, references bool) (SnapshotGraph, error) {
	graph := SnapshotGraph{
		Files: make(map[string]SnapshotFile, len(files)), Uses: make(map[string][]string), UsedBy: make(map[string][]string),
	}
	index := make(map[string][]Symbol)
	extractor := symbols.New()
	defer extractor.Close()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return SnapshotGraph{}, err
		}
		content, err := source.ReadFile(ctx, file.Path)
		if err != nil {
			return SnapshotGraph{}, err
		}
		if hashutil.IsProbablyText(content) {
			file.Symbols, err = extractor.ExtractContext(ctx, file.Language, content)
			if err != nil {
				return SnapshotGraph{}, fmt.Errorf("codemap: index %s: %w", file.Path, err)
			}
			if references {
				names := make(map[string]bool, len(file.Symbols))
				for _, s := range file.Symbols {
					if !names[s.Name] {
						index[s.Name] = append(index[s.Name], Symbol{Path: file.Path})
						names[s.Name] = true
					}
				}
			}
		}
		graph.Files[file.Path] = file
	}
	if !references {
		return graph, ctx.Err()
	}
	edgeCount := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return SnapshotGraph{}, err
		}
		if len(graph.Files[file.Path].Symbols) == 0 {
			continue
		}
		content, err := source.ReadFile(ctx, file.Path)
		if err != nil {
			return SnapshotGraph{}, err
		}
		seenNames, targets := make(map[string]bool), make(map[string]bool)
		for len(content) > 0 {
			if err := ctx.Err(); err != nil {
				return SnapshotGraph{}, err
			}
			var line []byte
			line, content, _ = bytes.Cut(content, []byte{'\n'})
			for _, word := range identifier.FindAll(line, -1) {
				name := string(word)
				candidates := index[name]
				if len(candidates) == 0 || seenNames[name] {
					continue
				}
				seenNames[name] = true
				for _, target := range referenceTargets(candidates, file.Path) {
					if target.Path == file.Path || targets[target.Path] {
						continue
					}
					if edgeCount == maxSnapshotEdges {
						graph.Incomplete = true
						return graph, nil
					}
					edgeCount++
					targets[target.Path] = true
					graph.Uses[file.Path] = append(graph.Uses[file.Path], target.Path)
					graph.UsedBy[target.Path] = append(graph.UsedBy[target.Path], file.Path)
				}
			}
		}
	}
	return graph, ctx.Err()
}

// SignatureLines is deliberately called only for admitted output files.
func SignatureLines(content []byte, file SnapshotFile, remaining int) (map[uint32]string, int, bool) {
	result := make(map[uint32]string)
	if remaining == 0 {
		return result, remaining, len(file.Symbols) > 0
	}
	lines := bytes.Split(content, []byte{'\n'})
	goHeaders := make(map[uint32]string)
	if file.Language == "go" {
		fset := token.NewFileSet()
		if parsed, err := parser.ParseFile(fset, "", content, parser.SkipObjectResolution); err == nil {
			for _, decl := range parsed.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					start, end := fset.Position(fn.Pos()), fset.Position(fn.Body.Lbrace)
					goHeaders[uint32(start.Line-1)] = strings.TrimSpace(string(content[start.Offset:end.Offset]))
				}
			}
		}
	}
	omitted := false
	for _, s := range file.Symbols {
		if _, exists := result[s.StartLine]; exists {
			continue
		}
		value := s.Name
		if int(s.StartLine) < len(lines) {
			value = strings.TrimSpace(string(lines[s.StartLine]))
		}
		if header, ok := goHeaders[s.StartLine]; ok {
			value = header
		}
		if len(value) > remaining {
			omitted = true
			continue
		}
		result[s.StartLine] = value
		remaining -= len(value)
	}
	return result, remaining, omitted
}
