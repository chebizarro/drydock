package repository

import (
	"context"
	"fmt"
	"path"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/contextbuilder"
	"git.sharegap.net/cascadia/drydock/internal/safepath"
)

// PathFilter constrains root-relative file paths. Includes are literal files or
// directory prefixes. Excludes are files, directory prefixes, or path.Match
// glob patterns (without ** recursion). Excludes win. Extensions are
// case-insensitive with an optional leading dot.
type PathFilter struct {
	Include, Exclude, Extensions []string
}

// Compile returns a reusable path predicate for slash-separated snapshot paths.
func (f PathFilter) Compile() (func(string) bool, error) {
	includes := make([]string, 0, len(f.Include))
	for _, name := range f.Include {
		n, err := normalizeFilter(name)
		if err != nil {
			return nil, err
		}
		includes = append(includes, n)
	}
	excludes := make([]string, 0, len(f.Exclude))
	for _, pattern := range f.Exclude {
		n, err := normalizeFilter(pattern)
		if err != nil {
			return nil, err
		}
		if _, err := path.Match(n, ""); err != nil {
			return nil, fmt.Errorf("%w: invalid exclusion: %v", ErrUnsafePath, err)
		}
		excludes = append(excludes, n)
	}
	extensions := make(map[string]bool, len(f.Extensions))
	for _, ext := range f.Extensions {
		ext = strings.ToLower(strings.TrimSpace(ext))
		if ext != "" && !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		extensions[ext] = true
	}
	return func(name string) bool {
		if len(extensions) > 0 && !extensions[strings.ToLower(path.Ext(name))] {
			return false
		}
		for _, prefix := range excludes {
			if withinPrefix(name, prefix) {
				return false
			}
			if matched, _ := path.Match(prefix, name); matched {
				return false
			}
		}
		if len(includes) == 0 {
			return true
		}
		for _, prefix := range includes {
			if withinPrefix(name, prefix) {
				return true
			}
		}
		return false
	}, nil
}

func normalizeFilter(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return ".", nil
	}
	name, err := safepath.Normalize(value, true)
	return name, translateError(err)
}

func withinPrefix(name, prefix string) bool {
	return prefix == "." || name == prefix || strings.HasPrefix(name, prefix+"/")
}

// FilteredSearchRequest combines search options and a filter applied before
// any file is read and before the result limit is evaluated.
type FilteredSearchRequest struct {
	SearchOptions
	Filter PathFilter
}

// FilteredSearchResult contains ordered matches and indicates whether there
// was at least one additional eligible hit.
type FilteredSearchResult struct {
	Hits      []SearchHit
	Truncated bool
}

// SearchFiltered searches this immutable snapshot in path-then-line order.
func (s *Snapshot) SearchFiltered(ctx context.Context, req FilteredSearchRequest) (FilteredSearchResult, error) {
	if s == nil || s.inner == nil {
		return FilteredSearchResult{}, ErrInvalidRoot
	}
	accept, err := req.Filter.Compile()
	if err != nil {
		return FilteredSearchResult{}, err
	}
	hits, truncated, err := contextbuilder.NewContentSearchFacade().SearchFiltered(ctx, snapshotSource{s.inner}, contextbuilder.ContentSearchRequest{
		Query: req.Query, Path: req.Path, Regex: req.Regex, TestsOnly: req.TestsOnly, MaxResults: req.MaxResults,
	}, accept)
	if err != nil {
		return FilteredSearchResult{}, translateError(err)
	}
	result := FilteredSearchResult{Hits: make([]SearchHit, 0, len(hits)), Truncated: truncated}
	for _, hit := range hits {
		result.Hits = append(result.Hits, SearchHit(hit))
	}
	return result, nil
}
