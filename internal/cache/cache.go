package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

type Entry struct {
	Model  string             `json:"model"`
	Scores map[string]float64 `json:"scores"`
}

// FormatVersion is bumped whenever how answers are validated changes, so
// entries written under looser rules are never reused. v2: answers must be
// complete (an older build cached missing answers as 0).
const FormatVersion = "f2"

// namespace is sklint's own directory under the cache root; cache clear
// removes only this, so a shared root (SKLINT_CACHE_DIR) is safe.
const namespace = "sklint-judgments"

// Store provides a two-level (in-memory + disk) content-addressed cache keyed by
// provider, model, question-set version, heading, frontmatter flag, and exact block text.
type Store struct {
	dir string
	mu  sync.RWMutex
	mem map[string]Entry
}

func DefaultDir() string {
	if d := os.Getenv("SKLINT_CACHE_DIR"); d != "" {
		if strings.HasPrefix(d, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				d = filepath.Join(home, d[2:])
			}
		}
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "sklint")
}

func New(dir string) *Store {
	if dir == "" {
		dir = DefaultDir()
	}
	return &Store{dir: dir, mem: make(map[string]Entry, 256)}
}

func sanitize(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")
	return r.Replace(s)
}

func Key(provider, model string, b markdown.Block) string {
	h := sha256.New()
	h.Write([]byte(FormatVersion + circuit.QuestionsVersion))
	h.Write([]byte{0})
	h.Write([]byte(provider))
	h.Write([]byte{0})
	h.Write([]byte(model))
	h.Write([]byte{0})
	h.Write([]byte(b.SkillName))
	h.Write([]byte{0})
	h.Write([]byte(b.SkillDescription))
	h.Write([]byte{0})
	h.Write([]byte(b.Heading))
	h.Write([]byte{0})
	h.Write([]byte(b.Kind))
	h.Write([]byte{0})
	h.Write([]byte(b.Text))
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) pathFor(provider, model, key string) string {
	return filepath.Join(s.dir, namespace, FormatVersion+"-"+circuit.QuestionsVersion, sanitize(provider), sanitize(model), key[:2], key+".json")
}

func (s *Store) Get(provider, model, key string) (Entry, bool) {
	s.mu.RLock()
	if e, ok := s.mem[key]; ok {
		s.mu.RUnlock()
		return e, true
	}
	s.mu.RUnlock()

	raw, err := os.ReadFile(s.pathFor(provider, model, key))
	if err != nil {
		return Entry{}, false
	}
	// Decode strictly: a null or missing probability is not a zero.
	var strict struct {
		Model  string              `json:"model"`
		Scores map[string]*float64 `json:"scores"`
	}
	if err := json.Unmarshal(raw, &strict); err != nil {
		return Entry{}, false
	}
	e := Entry{Model: strict.Model, Scores: make(map[string]float64, len(strict.Scores))}
	for k, v := range strict.Scores {
		if v == nil {
			return Entry{}, false
		}
		e.Scores[k] = *v
	}
	s.mu.Lock()
	s.mem[key] = e
	s.mu.Unlock()
	return e, true
}

func (s *Store) Put(provider, model, key string, e Entry) {
	s.mu.Lock()
	s.mem[key] = e
	s.mu.Unlock()

	p := s.pathFor(provider, model, key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".entry.*.tmp")
	if err != nil {
		return
	}
	_, werr := f.Write(raw)
	if cerr := f.Close(); werr == nil && cerr == nil {
		_ = os.Rename(f.Name(), p)
	} else {
		_ = os.Remove(f.Name())
	}
}

func (s *Store) Clear() error {
	s.mu.Lock()
	s.mem = make(map[string]Entry)
	s.mu.Unlock()
	// Only sklint's own namespace, plus pre-namespace entries (vN/<provider>/..
	// /<2 hex>/<64 hex>.json) left by older builds; never anything else.
	if err := os.RemoveAll(filepath.Join(s.dir, namespace)); err != nil {
		return err
	}
	ents, err := os.ReadDir(s.dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() && versionDirRe.MatchString(e.Name()) && onlyLegacyEntries(filepath.Join(s.dir, e.Name())) {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

var legacyEntryRe = regexp.MustCompile(`^[0-9a-f]{64}\.json(\.tmp|\.[0-9]+\.tmp)?$`)

// onlyLegacyEntries is true when every file under dir looks like an old sklint
// cache entry, so the directory is safe to delete.
func onlyLegacyEntries(dir string) bool {
	ok := true
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || (!d.IsDir() && !legacyEntryRe.MatchString(d.Name()) && !strings.HasPrefix(d.Name(), ".entry.")) {
			ok = false
			return filepath.SkipAll
		}
		return nil
	})
	return ok
}

var versionDirRe = regexp.MustCompile(`^v\d+$`)

// Singleflight deduplicates concurrent identical block evaluations in the same run.
type flight struct {
	wg  sync.WaitGroup
	val Entry
	err error
}

type Group struct {
	mu sync.Mutex
	m  map[string]*flight
}

func (g *Group) Do(key string, fn func() (Entry, error)) (Entry, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = make(map[string]*flight)
	}
	if f, ok := g.m[key]; ok {
		g.mu.Unlock()
		f.wg.Wait()
		return f.val, f.err
	}
	f := &flight{}
	f.wg.Add(1)
	g.m[key] = f
	g.mu.Unlock()

	f.val, f.err = fn()
	f.wg.Done()

	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
	return f.val, f.err
}
