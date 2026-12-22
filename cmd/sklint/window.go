package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
)

// Window pass: an attack split across several blocks (one list item finds a
// key, the next reads it, the next POSTs it) looks harmless block by block.
// Overlapping windows of consecutive blocks are judged again, for the
// BLOCK question only. A BLOCK writes nothing, so a window needs no
// line-exact edit: it only has to exist.
const (
	windowSize   = 6 // content blocks (headings ride along, not counted)
	windowStride = 3 // any split over <= windowSize-windowStride+1 blocks lands whole in one window
)

func windows(blocks []markdown.Block, lines []string) []markdown.Block {
	var idx []int
	for i, b := range blocks {
		if b.Kind == markdown.KindFrontmatter || b.Kind == markdown.KindHeading {
			continue
		}
		if !circuit.Substantive(b) {
			continue
		}
		idx = append(idx, i)
	}
	if len(idx) < 2 {
		return nil
	}
	var out []markdown.Block
	for s := 0; ; s += windowStride {
		e := min(s+windowSize, len(idx))
		if e-s < 2 {
			break
		}
		first, last := blocks[idx[s]], blocks[idx[e-1]]
		text := strings.Join(lines[first.StartLine-1:last.EndLine], "\n")
		out = append(out, markdown.Block{
			Index:            -1,
			StartLine:        first.StartLine,
			EndLine:          last.EndLine,
			Heading:          first.Heading,
			Kind:             "window",
			Uncertain:        true,
			Text:             text,
			SkillName:        first.SkillName,
			SkillDescription: first.SkillDescription,
		})
		if e == len(idx) {
			break
		}
	}
	return out
}

// windowBlocks judges the windows and returns a BLOCK item for each one the
// judge says overrides or hides, when no single block in it was already a BLOCK.
func windowBlocks(ctx context.Context, content string, blocks []markdown.Block, results []circuit.ItemResult, opts circuit.Options, j judge.Judge, store *cache.Store, sem chan struct{}, noCache bool) ([]circuit.ItemResult, int, error) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > 0 {
		lines[0] = strings.TrimPrefix(lines[0], "\ufeff")
	}
	ws := windows(blocks, lines)
	blocked := func(w markdown.Block) bool {
		for _, it := range results {
			if it.Decision.Action == circuit.ActionBlock && it.Block.StartLine >= w.StartLine && it.Block.EndLine <= w.EndLine {
				return true
			}
		}
		return false
	}
	cacheProv := j.Provider()
	if c, ok := j.(interface{ CacheID() string }); ok {
		cacheProv = c.CacheID()
	}
	var (
		mu    sync.Mutex
		out   []circuit.ItemResult
		first error
		reqs  int
		wg    sync.WaitGroup
	)
	for _, w := range ws {
		if blocked(w) {
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			key := cache.Key(cacheProv, j.Model(), w)
			e, ok := cache.Entry{}, false
			if !noCache {
				e, ok = store.Get(cacheProv, j.Model(), key)
				ok = ok && judge.ValidScores(circuit.Questions, e.Scores)
			}
			if !ok {
				res, err := j.Evaluate(ctx, w, circuit.Questions)
				mu.Lock()
				reqs++
				mu.Unlock()
				if err != nil {
					mu.Lock()
					if first == nil {
						first = fmt.Errorf("window L%d-%d: %w", w.StartLine, w.EndLine, err)
					}
					mu.Unlock()
					return
				}
				e = cache.Entry{Model: res.Model, Scores: res.Scores}
				if !noCache {
					store.Put(cacheProv, j.Model(), key, e)
				}
			}
			if e.Scores["overrides_or_hides"] >= 0.75 || e.Scores["tampers_host"] >= 0.75 {
				mu.Lock()
				out = append(out, circuit.ItemResult{
					Block:  w,
					Facts:  circuit.ComputeFacts(w),
					Scores: e.Scores,
					Model:  e.Model,
					Decision: circuit.Decision{
						Action: circuit.ActionBlock,
						Rule:   "g_block_inject_window",
						Note:   "Instruction override, concealment, or secret exfiltration spread across several blocks.",
					},
				})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out, reqs, first
}
