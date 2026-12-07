package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// existingIndex answers "does a file with this name already exist somewhere
// under these folders?" for every track of a run. Each folder is walked once,
// on first use, however many tracks ask. Workers may share one index.
type existingIndex struct {
	mu      sync.Mutex
	roots   map[string]*rootIndex
	walked  int
	walkDir func(root string) map[string][]string
}

type rootIndex struct {
	once   sync.Once
	byName map[string][]string // case-folded file name -> paths, in walk order
}

func newExistingIndex() *existingIndex {
	return &existingIndex{roots: map[string]*rootIndex{}, walkDir: walkNames}
}

// walks reports how many folder walks the index has done.
func (x *existingIndex) walks() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.walked
}

func (x *existingIndex) root(path string) *rootIndex {
	x.mu.Lock()
	defer x.mu.Unlock()
	entry, ok := x.roots[path]
	if !ok {
		entry = &rootIndex{}
		x.roots[path] = entry
	}
	return entry
}

// find returns the first usable file named filename under roots, searched in
// order, or "" when there is none. A candidate is checked when it is used, so
// a file that vanished or is empty since the walk is skipped. The destination
// itself never counts.
func (x *existingIndex) find(destinationPath string, filename string, roots []string) (string, error) {
	destinationAbs, err := filepath.Abs(destinationPath)
	if err != nil {
		return "", err
	}
	key := foldKey(filename)

	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			continue
		}
		entry := x.root(root)
		entry.once.Do(func() {
			entry.byName = x.walkDir(root)
			x.mu.Lock()
			x.walked++
			x.mu.Unlock()
		})
		for _, candidate := range entry.byName[key] {
			candidateInfo, err := os.Stat(candidate)
			if err != nil || !candidateInfo.Mode().IsRegular() || candidateInfo.Size() == 0 {
				continue
			}
			if candidate == destinationAbs {
				continue
			}
			return candidate, nil
		}
	}
	return "", nil
}

// walkNames lists every file under root by case-folded name.
func walkNames(root string) map[string][]string {
	names := map[string][]string{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil
		}
		key := foldKey(entry.Name())
		names[key] = append(names[key], absolute)
		return nil
	})
	return names
}

// foldKey maps a name to a key that is equal for exactly the names
// strings.EqualFold treats as equal: every rune becomes the smallest member
// of its case-folding orbit.
func foldKey(name string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			smallest = min(smallest, folded)
		}
		return smallest
	}, name)
}
