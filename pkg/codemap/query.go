package codemap

import (
	"context"
	"fmt"
	"sort"
	"strings"

	internalcodemap "git.sharegap.net/cascadia/drydock/internal/codemap"
	"git.sharegap.net/cascadia/drydock/internal/safepath"
	"git.sharegap.net/cascadia/drydock/pkg/repository"
)

// Direction selects the direction of file-level reference traversal.
type Direction string

const (
	SeedsOnly Direction = ""
	Uses      Direction = "uses"
	UsedBy    Direction = "used_by"
	Both      Direction = "both"
)

// GraphRequest selects files or directory prefixes in one authorized
// snapshot. "." selects all recognized source files. Depth defaults to 1 and
// cannot exceed 4. MaxFiles defaults to 100 and cannot exceed 1000.
// MaxSignatureBytes defaults to 64 KiB and cannot exceed 1 MiB.
type GraphRequest struct {
	Seeds             []string
	Direction         Direction
	Depth, MaxFiles   int
	Signatures        bool
	MaxSignatureBytes int
}

// GraphFile describes one file, ordered by distance from the nearest seed,
// then by path. Signatures contains declaration text keyed by zero-based line
// only if requested; Symbols contains metadata independent of that choice.
type GraphFile struct {
	Path, Language string
	Distance       int
	Symbols        []SourceSymbol
	Signatures     map[uint32]string
}

// GraphResult is a projection of one immutable snapshot. Truncated means an
// output or indexing bound omitted data. UpdatesPending reports incomplete
// indexing (for example, an available graph prefix reached an indexing bound).
// This synchronous implementation does not enqueue any background work.
type GraphResult struct {
	Snapshot       repository.SnapshotDescriptor
	Files          []GraphFile
	UpdatesPending bool
	Truncated      bool
}

// QuerySnapshot queries only the supplied snapshot; it never opens a checkout,
// consults a live ref, or resolves references outside the snapshot's allowlist.
// References are lexical declaration-name matches, not compiler resolution.
// A committed snapshot produces a committed graph; local copies describe the
// captured working files. The Builder's Git cache and LSP are not used.
func (b *Builder) QuerySnapshot(ctx context.Context, snapshot *repository.Snapshot, req GraphRequest) (GraphResult, error) {
	if err := ctx.Err(); err != nil {
		return GraphResult{}, err
	}
	if b == nil || b.inner == nil || snapshot == nil || snapshot.Descriptor().ID == "" {
		return GraphResult{}, fmt.Errorf("codemap: initialized builder and snapshot required")
	}
	if len(req.Seeds) == 0 || len(req.Seeds) > 256 || req.Depth < 0 || req.Depth > 4 ||
		req.MaxFiles < 0 || req.MaxFiles > 1000 || req.MaxSignatureBytes < 0 || req.MaxSignatureBytes > 1<<20 {
		return GraphResult{}, fmt.Errorf("codemap: invalid graph budget or seed count")
	}
	switch req.Direction {
	case SeedsOnly, Uses, UsedBy, Both:
	default:
		return GraphResult{}, fmt.Errorf("codemap: unknown graph direction %q", req.Direction)
	}
	seeds := make([]string, 0, len(req.Seeds))
	for _, seed := range req.Seeds {
		name, err := safepath.Normalize(seed, true)
		if err != nil {
			return GraphResult{}, fmt.Errorf("%w: invalid graph seed", repository.ErrUnsafePath)
		}
		seeds = append(seeds, name)
	}
	entries, err := snapshot.Tree(ctx, repository.TreeOptions{})
	if err != nil {
		return GraphResult{}, err
	}
	isSeed := func(name string) bool {
		for _, seed := range seeds {
			if seed == "." || name == seed || strings.HasPrefix(name, seed+"/") {
				return true
			}
		}
		return false
	}
	limit := req.MaxFiles
	if limit == 0 {
		limit = 100
	}
	sigBudget := req.MaxSignatureBytes
	if sigBudget == 0 {
		sigBudget = 64 << 10
	}
	result := GraphResult{Snapshot: snapshot.Descriptor(), Files: []GraphFile{}}
	// Prefer seed files when selecting the bounded indexing input.
	files := make([]internalcodemap.SnapshotFile, 0, min(len(entries), internalcodemap.MaxSnapshotFiles))
	var size int64
	for _, seedPass := range []bool{true, false} {
		if !seedPass && req.Direction == SeedsOnly {
			break
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return GraphResult{}, err
			}
			if isSeed(entry.Path) != seedPass {
				continue
			}
			language, ok := DetectLanguage(entry.Path)
			if !ok {
				continue
			}
			if !language.Available || entry.Size > internalcodemap.MaxSnapshotFileBytes ||
				len(files) >= internalcodemap.MaxSnapshotFiles || size+entry.Size > internalcodemap.MaxSnapshotBytes {
				result.UpdatesPending, result.Truncated = true, true
				continue
			}
			if req.Direction == SeedsOnly && len(files) == limit {
				result.Truncated = true
				break
			}
			size += entry.Size
			files = append(files, internalcodemap.SnapshotFile{Path: entry.Path, Language: language.ID})
		}
	}
	graph, err := internalcodemap.IndexSnapshot(ctx, snapshot, files, req.Direction != SeedsOnly)
	if err != nil {
		return GraphResult{}, err
	}
	result.UpdatesPending = result.UpdatesPending || graph.Incomplete
	result.Truncated = result.Truncated || graph.Incomplete
	seen := make(map[string]bool, len(files))
	var frontier []string
	for _, file := range files {
		if isSeed(file.Path) {
			frontier = append(frontier, file.Path)
			seen[file.Path] = true
		}
	}
	for distance := 0; len(frontier) > 0; distance++ {
		sort.Strings(frontier)
		var next []string
		for _, name := range frontier {
			if err := ctx.Err(); err != nil {
				return GraphResult{}, err
			}
			if len(result.Files) >= limit {
				result.Truncated = true
				return result, nil
			}
			meta := graph.Files[name]
			file := GraphFile{Path: name, Language: meta.Language, Distance: distance, Symbols: sourceSymbols(meta.Symbols)}
			if req.Signatures && len(file.Symbols) > 0 {
				content, err := snapshot.ReadFile(ctx, name)
				if err != nil {
					return GraphResult{}, err
				}
				var omitted bool
				file.Signatures, sigBudget, omitted = internalcodemap.SignatureLines(content, meta, sigBudget)
				result.Truncated = result.Truncated || omitted
			}
			result.Files = append(result.Files, file)
			add := func(neighbors []string) {
				for _, n := range neighbors {
					if !seen[n] {
						seen[n] = true
						next = append(next, n)
					}
				}
			}
			if req.Direction != SeedsOnly && distance < max(req.Depth, 1) {
				if req.Direction == Uses || req.Direction == Both {
					add(graph.Uses[name])
				}
				if req.Direction == UsedBy || req.Direction == Both {
					add(graph.UsedBy[name])
				}
			}
		}
		frontier = next
	}
	if err := ctx.Err(); err != nil {
		return GraphResult{}, err
	}
	return result, nil
}
