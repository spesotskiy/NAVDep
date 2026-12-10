package nav

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// Object is one accepted object text file.
type Object struct {
	Key      string // prefix plus id, for example c12
	Prefix   string
	ID       int
	TypeName string // Table, Codeunit, ...
	Name     string // name from the OBJECT header
	Path     string
}

// Catalog is the prefix+id index of one folder and a case-insensitive name index.
// A name shared by two objects of the same type does not resolve.
type Catalog struct {
	Objects map[string]Object
	byName  map[nameKey]nameHit
}

type nameKey struct {
	prefix string
	name   string
}

type nameHit struct {
	key       string
	ambiguous bool
}

type indexedObject struct {
	key  string
	refs []Ref
}

type fileCandidate struct {
	name   string
	parsed FileName
}

type scanResult struct {
	obj  Object
	refs []Ref
	warn string
	ok   bool
}

// ReadCatalog indexes top-level "*.txt" object files in folder.
// Subfolders and names that are not "{prefix}{id} - {name}.txt" are ignored.
// A file whose OBJECT type or id disagrees with the file name is skipped and
// listed in warnings. When two files share a key, the first in name order is kept.
func ReadCatalog(folder string) (*Catalog, []string, error) {
	cat, _, warnings, err := scanCatalog(folder, false)
	return cat, warnings, err
}

func scanCatalog(folder string, withRefs bool) (*Catalog, []indexedObject, []string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, nil, nil, err
	}

	candidates := make([]fileCandidate, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		parsed, ok := ParseFileName(name)
		if !ok {
			continue
		}
		candidates = append(candidates, fileCandidate{name: name, parsed: parsed})
	}

	results := make([]scanResult, len(candidates))
	if len(candidates) > 0 {
		workers := runtime.GOMAXPROCS(0)
		if workers > 16 {
			workers = 16
		}
		if workers > len(candidates) {
			workers = len(candidates)
		}
		if workers < 1 {
			workers = 1
		}

		process := func(idx int, rawBuf, decBuf []byte, col *refCollector) ([]byte, []byte) {
			cand := candidates[idx]
			path := filepath.Join(folder, cand.name)
			var data []byte
			var err error
			data, rawBuf, err = readFileInto(path, rawBuf)
			if err != nil {
				results[idx].warn = fmt.Sprintf("%s: %s", cand.name, err)
				return rawBuf, decBuf
			}
			var textBuf []byte
			textBuf, decBuf = decodeTextBytes(data, decBuf)
			header, kind, ok := readHeaderBytes(textBuf)
			if !ok {
				results[idx].warn = fmt.Sprintf("%s: %s", cand.name, kind)
				return rawBuf, decBuf
			}
			wantType, _ := TypeName(cand.parsed.Prefix)
			if !strings.EqualFold(header.TypeName, wantType) {
				results[idx].warn = fmt.Sprintf("%s: OBJECT type %s does not match file type %s", cand.name, header.TypeName, wantType)
				return rawBuf, decBuf
			}
			if header.ID != cand.parsed.ID {
				results[idx].warn = fmt.Sprintf("%s: OBJECT id %d does not match file id %d", cand.name, header.ID, cand.parsed.ID)
				return rawBuf, decBuf
			}
			var refs []Ref
			if withRefs {
				refs = extractRefsBytes(textBuf, col)
			}
			results[idx] = scanResult{
				obj: Object{
					Key:      cand.parsed.Key,
					Prefix:   cand.parsed.Prefix,
					ID:       cand.parsed.ID,
					TypeName: wantType,
					Name:     header.Name,
					Path:     path,
				},
				refs: refs,
				ok:   true,
			}
			return rawBuf, decBuf
		}

		if workers == 1 {
			var rawBuf, decBuf []byte
			var col refCollector
			for i := range candidates {
				rawBuf, decBuf = process(i, rawBuf, decBuf, &col)
			}
		} else {
			var nextIdx atomic.Int64
			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					var rawBuf, decBuf []byte
					var col refCollector
					for {
						idx := int(nextIdx.Add(1) - 1)
						if idx >= len(candidates) {
							return
						}
						rawBuf, decBuf = process(idx, rawBuf, decBuf, &col)
					}
				}()
			}
			wg.Wait()
		}
	}

	cat := &Catalog{
		Objects: make(map[string]Object, len(candidates)),
		byName:  make(map[nameKey]nameHit, len(candidates)),
	}
	var indexed []indexedObject
	if withRefs {
		indexed = make([]indexedObject, 0, len(candidates))
	}
	var warnings []string
	for i, cand := range candidates {
		res := &results[i]
		if !res.ok {
			warnings = append(warnings, res.warn)
			continue
		}
		if _, exists := cat.Objects[res.obj.Key]; exists {
			warnings = append(warnings, fmt.Sprintf("%s: duplicate object %s", cand.name, res.obj.Key))
			continue
		}
		cat.Objects[res.obj.Key] = res.obj
		cat.addName(res.obj.Prefix, res.obj.Name, res.obj.Key)
		if withRefs {
			indexed = append(indexed, indexedObject{key: res.obj.Key, refs: res.refs})
		}
	}
	return cat, indexed, warnings, nil
}

// readFileInto reads path into reusable buffer buf, returning the file contents
// slice and the (possibly grown) backing buffer.
func readFileInto(path string, buf []byte) ([]byte, []byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, buf, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, buf, err
	}
	size := info.Size()
	if size <= 0 || !info.Mode().IsRegular() {
		data, err := io.ReadAll(f)
		return data, buf, err
	}
	need := int(size)
	if cap(buf) < need {
		buf = make([]byte, need)
	} else {
		buf = buf[:need]
	}
	n := 0
	for n < need {
		m, err := f.Read(buf[n:])
		n += m
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, buf, err
		}
	}
	return buf[:n], buf, nil
}

// readHeaderBytes returns the first non-empty line when it is an OBJECT header.
// kind is the warning text used when the file is skipped.
func readHeaderBytes(text []byte) (ObjectHeader, string, bool) {
	line := firstContentLineBytes(text)
	if len(line) == 0 || !isObjectLineBytes(line) {
		return ObjectHeader{}, "missing OBJECT header", false
	}
	header, ok := ParseObjectHeader(string(line))
	if !ok {
		return ObjectHeader{}, "invalid OBJECT header", false
	}
	return header, "", true
}

func isObjectLineBytes(line []byte) bool {
	if len(line) < 6 || !eqFoldASCIIBytes(line[:6], "object") {
		return false
	}
	if len(line) == 6 {
		return true
	}
	b := line[6]
	if b < utf8.RuneSelf {
		return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
	}
	r, _ := utf8.DecodeRune(line[6:])
	return unicode.IsSpace(r)
}

func firstContentLineBytes(text []byte) []byte {
	start := 0
	for start < len(text) {
		rel := bytes.IndexByte(text[start:], '\n')
		end := len(text)
		next := len(text)
		if rel >= 0 {
			end = start + rel
			next = end + 1
		}
		line := text[start:end]
		if len(line) >= 3 && line[0] == 0xEF && line[1] == 0xBB && line[2] == 0xBF {
			line = line[3:]
		}
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			return line
		}
		if rel < 0 {
			return nil
		}
		start = next
	}
	return nil
}

func (c *Catalog) addName(prefix, name, key string) {
	nk := nameKey{prefix: prefix, name: strings.ToLower(name)}
	if hit, ok := c.byName[nk]; ok {
		hit.ambiguous = true
		hit.key = ""
		c.byName[nk] = hit
		return
	}
	c.byName[nk] = nameHit{key: key}
}

// Object returns the catalog entry for a key. The key match is case-insensitive.
func (c *Catalog) Object(key string) (Object, bool) {
	if c == nil {
		return Object{}, false
	}
	canon, ok := CanonicalKey(key)
	if !ok {
		return Object{}, false
	}
	obj, ok := c.Objects[canon]
	return obj, ok
}

// ResolveName returns the object key for a case-insensitive name.
// typeOrPrefix is a filename prefix (c), an OBJECT type (Codeunit), or a
// C/AL symbol (CODEUNIT, DATABASE). ok is false when the name is unknown or
// when more than one object of that type uses it.
func (c *Catalog) ResolveName(typeOrPrefix, name string) (string, bool) {
	if c == nil {
		return "", false
	}
	prefix, ok := PrefixForType(typeOrPrefix)
	if !ok {
		return "", false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", false
	}
	hit, ok := c.byName[nameKey{prefix: prefix, name: name}]
	if !ok || hit.ambiguous {
		return "", false
	}
	return hit.key, true
}

func (c *Catalog) lookupNameLower(prefix, lowerName string) (nameHit, bool) {
	if c == nil || lowerName == "" {
		return nameHit{}, false
	}
	hit, ok := c.byName[nameKey{prefix: prefix, name: lowerName}]
	return hit, ok
}
