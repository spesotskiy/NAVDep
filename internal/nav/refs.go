package nav

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ref is one compile-time reference found in an object text file.
// A numeric ref has Numeric set and an id, so Key is the object key even when
// that object file is not in the folder. A name ref has Numeric false and Name
// set; the caller resolves it with Catalog.ResolveName. This function does not
// see the catalog, so it does not decide whether a name is unresolved.
type Ref struct {
	Prefix  string
	ID      int
	Name    string
	Numeric bool
}

// Key returns the prefix+id key of a numeric reference.
func (r Ref) Key() (string, bool) {
	if !r.Numeric || r.Prefix == "" {
		return "", false
	}
	return r.Prefix + strconv.Itoa(r.ID), true
}

// asciiIdentTable classifies ASCII bytes:
//
//	0: non-identifier
//	1: ASCII letter A-Z, a-z
//	2: ASCII digit 0-9
//	3: underscore '_'
var asciiIdentTable [256]uint8

// keywordFirstLetter marks ASCII letters that can begin any keyword handled by
// the single-pass scanner (prose properties, TextConst, TableData, RDLC tag,
// SourceField, ObjectType, TableNo, TableRelation, :: symbols, and type words).
var keywordFirstLetter [256]bool

func init() {
	for b := 'a'; b <= 'z'; b++ {
		asciiIdentTable[b] = 1
	}
	for b := 'A'; b <= 'Z'; b++ {
		asciiIdentTable[b] = 1
	}
	for b := '0'; b <= '9'; b++ {
		asciiIdentTable[b] = 2
	}
	asciiIdentTable['_'] = 3

	for _, b := range []byte("acdfiopqrstxACDFIOPQRSTX") {
		keywordFirstLetter[b] = true
	}
}

// ExtractRefs returns the compile-time references in a NAV object text file.
// The object's own OBJECT header is ignored. Line comments and single-quoted
// C/AL strings are ignored; double quotes stay, because they are identifiers.
// Tooltips, captions, descriptions, option text, and TextConst values are ignored.
// The RDLC tag <Report xmlns= is ignored.
// TableData permission entries are ignored.
// SourceField=Table::Field names the table before ::. A matching VariableName
// is the XMLport element variable, not a separate object.
//
// Each reference is returned once, in source order. A body reference to the
// object's own id is still returned; dropping self-edges belongs to the graph.
func ExtractRefs(text string) []Ref {
	if text == "" {
		return nil
	}
	var c refCollector
	return extractRefsBytes([]byte(text), &c)
}

type numRefKey struct {
	prefix string
	id     int
}

type refCollector struct {
	refs     []Ref
	seenNum  map[numRefKey]struct{}
	seenName map[nameKey]struct{}
}

func (c *refCollector) reset() {
	c.refs = nil
	clear(c.seenNum)
	clear(c.seenName)
}

func (c *refCollector) add(r Ref) {
	if r.Prefix == "" {
		return
	}
	if len(r.Prefix) != 1 || r.Prefix[0] < 'a' || r.Prefix[0] > 'z' {
		r.Prefix = strings.ToLower(r.Prefix)
	}
	if r.Numeric {
		r.Name = ""
		if c.seenNum == nil {
			c.seenNum = make(map[numRefKey]struct{}, 16)
		}
		k := numRefKey{prefix: r.Prefix, id: r.ID}
		if _, ok := c.seenNum[k]; ok {
			return
		}
		c.seenNum[k] = struct{}{}
		c.refs = append(c.refs, r)
		return
	}
	r.Name = strings.TrimSpace(r.Name)
	r.ID = 0
	if r.Name == "" {
		return
	}
	if c.seenName == nil {
		c.seenName = make(map[nameKey]struct{}, 16)
	}
	k := nameKey{prefix: r.Prefix, name: strings.ToLower(r.Name)}
	if _, ok := c.seenName[k]; ok {
		return
	}
	c.seenName[k] = struct{}{}
	c.refs = append(c.refs, r)
}

// extractRefsBytes scans buf in-place (mutating buf) and returns the references found.
func extractRefsBytes(buf []byte, c *refCollector) []Ref {
	c.reset()
	if len(buf) >= 3 && buf[0] == 0xEF && buf[1] == 0xBB && buf[2] == 0xBF {
		buf = buf[3:]
	}
	blankObjectHeaderBytes(buf)
	buf = maskCommentsAndStringsBytes(buf)

	n := len(buf)
	var vars map[string]struct{}
	varsReady := false
	i := 0
	for i < n {
		b := buf[i]
		if b == '"' {
			ni, _ := skipQuotedBytes(buf, i)
			if ni <= i {
				i++
			} else {
				i = ni
			}
			continue
		}
		if asciiIdentTable[b] != 1 {
			i++
			continue
		}
		j := i + 1
		for j < n && asciiIdentTable[buf[j]] == 1 {
			j++
		}
		if !keywordFirstLetter[b] {
			for j < n && asciiIdentTable[buf[j]] != 0 {
				j++
			}
			i = j
			continue
		}
		followedByDigit := false
		identContinues := false
		if j < n {
			nextB := buf[j]
			if nextB < utf8.RuneSelf {
				if nextB >= '0' && nextB <= '9' {
					followedByDigit = true
				} else if nextB == '_' {
					identContinues = true
				}
			} else {
				r, _ := utf8.DecodeRune(buf[j:])
				if unicode.IsDigit(r) {
					followedByDigit = true
				} else if isIdentCont(r) {
					identContinues = true
				}
			}
		}
		if identContinues || !atWordStartBytes(buf, i) {
			for j < n && asciiIdentTable[buf[j]] != 0 {
				j++
			}
			i = j
			continue
		}
		next := dispatchWord(buf, i, j, followedByDigit, c, &vars, &varsReady)
		if next > i {
			i = next
			continue
		}
		for j < n && asciiIdentTable[buf[j]] != 0 {
			j++
		}
		i = j
	}
	return c.refs
}

// dispatchWord handles an ASCII-letter word buf[i:j] that begins at a word start.
// Returns the next index (> i) if handled, or i if the word did not match.
func dispatchWord(buf []byte, i, j int, followedByDigit bool, c *refCollector, vars *map[string]struct{}, varsReady *bool) int {
	word := buf[i:j]
	wlen := j - i
	first := word[0] | 0x20

	if followedByDigit {
		switch first {
		case 't':
			if wlen == 5 && eqFoldASCIILower(word, "table") {
				if next, ok := tryTypedMatch(buf, i, j, "t", true, c); ok {
					return next
				}
			}
		case 'p':
			if wlen == 4 && eqFoldASCIILower(word, "page") {
				if next, ok := tryTypedMatch(buf, i, j, "p", false, c); ok {
					return next
				}
			}
		case 'f':
			if wlen == 4 && eqFoldASCIILower(word, "form") {
				if next, ok := tryTypedMatch(buf, i, j, "f", false, c); ok {
					return next
				}
			}
		case 'd':
			if wlen == 8 && eqFoldASCIILower(word, "dataport") {
				if next, ok := tryTypedMatch(buf, i, j, "d", false, c); ok {
					return next
				}
			}
		}
		return i
	}

	switch first {
	case 'a':
		switch wlen {
		case 9:
			if eqFoldASCIILower(word, "abouttext") {
				return tryProseAfter(buf, i, j)
			}
		case 10:
			if eqFoldASCIILower(word, "abouttitle") {
				return tryProseAfter(buf, i, j)
			}
		case 11:
			if eqFoldASCIILower(word, "abouttextml") {
				return tryProseAfter(buf, i, j)
			}
		case 12:
			if eqFoldASCIILower(word, "abouttitleml") {
				return tryProseAfter(buf, i, j)
			}
		case 21:
			if eqFoldASCIILower(word, "additionalsearchterms") {
				return tryProseAfter(buf, i, j)
			}
		case 23:
			if eqFoldASCIILower(word, "additionalsearchtermsml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'c':
		switch wlen {
		case 7:
			if eqFoldASCIILower(word, "caption") {
				return tryProseAfter(buf, i, j)
			}
		case 8:
			if eqFoldASCIILower(word, "codeunit") {
				return trySymbolOrTyped(buf, i, j, "c", c)
			}
		case 9:
			if eqFoldASCIILower(word, "captionml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'd':
		switch wlen {
		case 8:
			if (word[4] | 0x20) == 'p' {
				if eqFoldASCIILower(word, "dataport") {
					return trySymbolOrTyped(buf, i, j, "d", c)
				}
			} else if (word[4] | 0x20) == 'b' {
				if eqFoldASCIILower(word, "database") {
					if next, ok := trySymbolAfter(buf, j, "t", c); ok {
						return next
					}
				}
			}
		case 11:
			if eqFoldASCIILower(word, "description") {
				return tryProseAfter(buf, i, j)
			}
		case 13:
			if eqFoldASCIILower(word, "descriptionml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'f':
		if wlen == 4 && eqFoldASCIILower(word, "form") {
			return trySymbolOrTyped(buf, i, j, "f", c)
		}
	case 'i':
		switch wlen {
		case 17:
			if eqFoldASCIILower(word, "instructionaltext") {
				return tryProseAfter(buf, i, j)
			}
		case 19:
			if eqFoldASCIILower(word, "instructionaltextml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'o':
		switch wlen {
		case 10:
			if eqFoldASCIILower(word, "objecttype") {
				if next, ok := tryEventAfter(buf, i, j, c); ok {
					return next
				}
			}
		case 12:
			if eqFoldASCIILower(word, "optionstring") {
				return tryProseAfter(buf, i, j)
			}
		case 13:
			if eqFoldASCIILower(word, "optioncaption") {
				return tryProseAfter(buf, i, j)
			}
		case 15:
			if eqFoldASCIILower(word, "optioncaptionml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'p':
		switch wlen {
		case 4:
			if eqFoldASCIILower(word, "page") {
				return trySymbolOrTyped(buf, i, j, "p", c)
			}
		case 24:
			if eqFoldASCIILower(word, "promotedactioncategories") {
				return tryProseAfter(buf, i, j)
			}
		case 26:
			if eqFoldASCIILower(word, "promotedactioncategoriesml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 'q':
		if wlen == 5 && eqFoldASCIILower(word, "query") {
			return trySymbolOrTyped(buf, i, j, "q", c)
		}
	case 'r':
		switch wlen {
		case 6:
			if (word[2] | 0x20) == 'c' {
				if eqFoldASCIILower(word, "record") {
					if next, ok := tryTypedMatch(buf, i, j, "t", false, c); ok {
						return next
					}
				}
			} else if (word[2] | 0x20) == 'p' {
				if eqFoldASCIILower(word, "report") {
					// Ignore the embedded RDLC layout tag <Report xmlns= so Report is not
					// read as a report named xmlns.
					const rdlcTag = "<report xmlns="
					if i > 0 && buf[i-1] == '<' && i-1+len(rdlcTag) <= len(buf) && eqFoldASCIIBytes(buf[i-1:i-1+len(rdlcTag)], rdlcTag) {
						blankSpan(buf, i-1, i-1+len(rdlcTag))
						return i - 1 + len(rdlcTag)
					}
					return trySymbolOrTyped(buf, i, j, "r", c)
				}
			}
		case 20:
			if eqFoldASCIILower(word, "requestfilterheading") {
				return tryProseAfter(buf, i, j)
			}
		case 22:
			if eqFoldASCIILower(word, "requestfilterheadingml") {
				return tryProseAfter(buf, i, j)
			}
		}
	case 's':
		if wlen == 11 && eqFoldASCIILower(word, "sourcefield") {
			return trySourceFieldAfter(buf, i, j, c, vars, varsReady)
		}
	case 't':
		switch wlen {
		case 5:
			if eqFoldASCIILower(word, "table") {
				if next, ok := tryTypedMatch(buf, i, j, "t", true, c); ok {
					return next
				}
			}
		case 7:
			if (word[1] | 0x20) == 'o' {
				if eqFoldASCIILower(word, "tooltip") {
					return tryProseAfter(buf, i, j)
				}
			} else if (word[1] | 0x20) == 'a' {
				if eqFoldASCIILower(word, "tableno") {
					if next, ok := tryTableNoAfter(buf, i, j, c); ok {
						return next
					}
				}
			}
		case 9:
			switch word[1] | 0x20 {
			case 'o':
				if eqFoldASCIILower(word, "tooltipml") {
					return tryProseAfter(buf, i, j)
				}
			case 'e':
				if eqFoldASCIILower(word, "textconst") {
					end := skipToSemicolonBytes(buf, j)
					blankSpan(buf, i, end)
					return end
				}
			case 'a':
				if eqFoldASCIILower(word, "tabledata") {
					span := tableDataSpanEndBytes(buf, j)
					if span > i {
						blankSpan(buf, i, span)
						return span
					}
				}
			}
		case 13:
			if eqFoldASCIILower(word, "tablerelation") {
				if next, ok := tryRelationAfter(buf, i, j, c); ok {
					return next
				}
			}
		}
	case 'x':
		if wlen == 7 && eqFoldASCIILower(word, "xmlport") {
			return trySymbolOrTyped(buf, i, j, "x", c)
		}
	}
	return i
}

// blankObjectHeaderBytes replaces the first OBJECT line with spaces in-place so
// "OBJECT Codeunit 12 Name" is not a reference to c12.
func blankObjectHeaderBytes(buf []byte) {
	lineStart := 0
	for lineStart < len(buf) {
		rel := bytes.IndexByte(buf[lineStart:], '\n')
		lineEnd := len(buf)
		next := len(buf)
		if rel >= 0 {
			lineEnd = lineStart + rel
			next = lineEnd + 1
		}
		line := buf[lineStart:lineEnd]
		if len(line) >= 3 && line[0] == 0xEF && line[1] == 0xBB && line[2] == 0xBF {
			line = line[3:]
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if rel < 0 {
				return
			}
			lineStart = next
			continue
		}
		if !isObjectLineBytes(trimmed) {
			return
		}
		for i := lineStart; i < lineEnd; i++ {
			buf[i] = ' '
		}
		return
	}
}

// maskCommentsAndStringsBytes drops // comments and single-quoted strings in-place.
// Double-quoted identifiers are copied through, including doubled quotes.
func maskCommentsAndStringsBytes(buf []byte) []byte {
	n := len(buf)
	w := 0
	i := 0
	for i < n {
		c := buf[i]
		if c == '/' && i+1 < n && buf[i+1] == '/' {
			i += 2
			rel := bytes.IndexByte(buf[i:], '\n')
			if rel < 0 {
				i = n
			} else {
				i += rel
			}
			continue
		}
		if c == '\'' {
			i++
			for i < n && buf[i] != '\n' {
				if buf[i] == '\'' {
					if i+1 < n && buf[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			buf[w] = ' '
			w++
			continue
		}
		if c == '"' {
			start := i
			i++
			for i < n && buf[i] != '\n' {
				if buf[i] == '"' {
					if i+1 < n && buf[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			if w != start {
				copy(buf[w:], buf[start:i])
			}
			w += i - start
			continue
		}
		start := i
		i++
		for i < n {
			b := buf[i]
			if b == '\'' || b == '"' || (b == '/' && i+1 < n && buf[i+1] == '/') {
				break
			}
			i++
		}
		if w != start {
			copy(buf[w:], buf[start:i])
		}
		w += i - start
	}
	return buf[:w]
}

func tryProseAfter(buf []byte, i, end int) int {
	j := skipHSpaceBytes(buf, end)
	if j >= len(buf) || buf[j] != '=' {
		return i
	}
	to := skipProseValueBytes(buf, j+1)
	blankSpan(buf, i, to)
	return to
}

func skipProseValueBytes(s []byte, i int) int {
	i = skipSpaceBytes(s, i)
	if i < len(s) && s[i] == '[' {
		i = skipBracketsBytes(s, i)
		i = skipHSpaceBytes(s, i)
		if i < len(s) && s[i] == ';' {
			i++
		}
		return i
	}
	return skipToSemicolonBytes(s, i)
}

func skipBracketsBytes(s []byte, i int) int {
	if i >= len(s) || s[i] != '[' {
		return i
	}
	depth := 0
	for i < len(s) {
		switch s[i] {
		case '"':
			ni, ok := skipQuotedBytes(s, i)
			if !ok || ni <= i {
				return len(s)
			}
			i = ni
		case '\'':
			ni := skipSingleQuotedBytes(s, i)
			if ni <= i {
				return len(s)
			}
			i = ni
		case '[':
			depth++
			i++
		case ']':
			depth--
			i++
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

func skipToSemicolonBytes(s []byte, i int) int {
	for i < len(s) {
		switch s[i] {
		case '"':
			ni, ok := skipQuotedBytes(s, i)
			if !ok || ni <= i {
				return len(s)
			}
			i = ni
		case '\'':
			ni := skipSingleQuotedBytes(s, i)
			if ni <= i {
				return len(s)
			}
			i = ni
		case ';':
			return i + 1
		case '}':
			return i
		default:
			i++
		}
	}
	return i
}

func skipSingleQuotedBytes(s []byte, i int) int {
	if i >= len(s) || s[i] != '\'' {
		return i
	}
	i++
	for i < len(s) {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return i
}

func blankSpan(buf []byte, from, to int) {
	if to > len(buf) {
		to = len(buf)
	}
	for j := from; j < to; j++ {
		if buf[j] != '\n' {
			buf[j] = ' '
		}
	}
}

func tableDataSpanEndBytes(s []byte, i int) int {
	i = skipHSpaceBytes(s, i)
	if i >= len(s) {
		return i
	}
	switch {
	case s[i] == '"':
		ni, ok := skipQuotedBytes(s, i)
		if !ok || ni <= i {
			return len(s)
		}
		i = ni
	case s[i] >= '0' && s[i] <= '9':
		_, ni, ok := readIntBytes(s, i)
		if !ok {
			return i
		}
		i = ni
	default:
		ni, ok := skipIdentBytes(s, i)
		if !ok {
			return i
		}
		i = ni
	}
	j := skipHSpaceBytes(s, i)
	if j < len(s) && s[j] == '=' {
		j++
		j = skipHSpaceBytes(s, j)
		for j < len(s) {
			if s[j] < utf8.RuneSelf {
				if asciiIdentTable[s[j]] != 1 {
					break
				}
				j++
				continue
			}
			r, size := utf8.DecodeRune(s[j:])
			if !unicode.IsLetter(r) {
				break
			}
			j += size
		}
		return j
	}
	return i
}

func trySymbolOrTyped(buf []byte, i, end int, prefix string, c *refCollector) int {
	if next, ok := trySymbolAfter(buf, end, prefix, c); ok {
		return next
	}
	if next, ok := tryTypedMatch(buf, i, end, prefix, false, c); ok {
		return next
	}
	return i
}

func trySymbolAfter(buf []byte, end int, prefix string, c *refCollector) (int, bool) {
	j := skipHSpaceBytes(buf, end)
	if j+1 >= len(buf) || buf[j] != ':' || buf[j+1] != ':' {
		return end, false
	}
	return addTargetBytes(buf, j+2, prefix, false, c)
}

// trySourceFieldAfter matches SourceField=Table::Field. The name before :: is a
// table, including a multi-word name such as "CAL Test Enabled Codeunit".
// The name after :: is a field, not an object. When that name is a
// VariableName in the same object, it is the element variable; the table is
// the SourceTable id already recorded on the element.
func trySourceFieldAfter(buf []byte, i, end int, c *refCollector, vars *map[string]struct{}, varsReady *bool) int {
	j := skipHSpaceBytes(buf, end)
	if j >= len(buf) || buf[j] != '=' {
		return i
	}
	name, after, ok := readSourceTableBytes(buf, j+1)
	if !ok {
		return i
	}
	raw := name
	if strings.HasPrefix(name, "<") && strings.HasSuffix(name, ">") {
		name = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(name, "<"), ">"))
	}
	if name != "" {
		if !*varsReady {
			*vars = variableNamesMaskedBytes(buf)
			*varsReady = true
		}
		if _, skip := (*vars)[strings.ToLower(raw)]; !skip {
			if _, skip := (*vars)[strings.ToLower(name)]; !skip {
				c.add(Ref{Prefix: "t", Name: name})
			}
		}
	}
	return skipSourceFieldBytes(buf, after)
}

// variableNamesMaskedBytes scans buf for VariableName= declarations while skipping
// prose properties, TextConst values, and TableData permissions outside double quotes.
// This is only invoked for files that actually contain SourceField=.
func variableNamesMaskedBytes(buf []byte) map[string]struct{} {
	names := map[string]struct{}{}
	n := len(buf)
	for i := 0; i < n; {
		b := buf[i]
		if b == '"' {
			// Scan inside double-quoted segment for VariableName as well, matching
			// the original full-text scan, while not matching prose/TableData inside quotes.
			endQuote, _ := skipQuotedBytes(buf, i)
			if endQuote <= i {
				i++
				continue
			}
			for k := i + 1; k < endQuote; k++ {
				if (buf[k] == 'V' || buf[k] == 'v') && k+12 <= n {
					if end, ok := keywordEndBytes(buf, k, "variablename", false); ok {
						j := skipHSpaceBytes(buf, end)
						if j < n && buf[j] == '=' {
							if name, next, ok := readSourceTableNameBytes(buf, j+1); ok {
								names[strings.ToLower(name)] = struct{}{}
								if next > k {
									k = next - 1
								}
							}
						}
					}
				}
			}
			i = endQuote
			continue
		}
		if b == 'V' || b == 'v' {
			if end, ok := keywordEndBytes(buf, i, "variablename", false); ok {
				j := skipHSpaceBytes(buf, end)
				if j < n && buf[j] == '=' {
					if name, next, ok := readSourceTableNameBytes(buf, j+1); ok {
						names[strings.ToLower(name)] = struct{}{}
						i = next
						continue
					}
					i = j + 1
					continue
				}
				i = end
				continue
			}
		}
		if asciiIdentTable[b] == 1 && keywordFirstLetter[b] && atWordStartBytes(buf, i) {
			j := i + 1
			for j < n && asciiIdentTable[buf[j]] == 1 {
				j++
			}
			if j == n || (buf[j] < utf8.RuneSelf && asciiIdentTable[buf[j]] == 0) {
				if next := skipMaskedSpanIfAny(buf, i, j); next > i {
					i = next
					continue
				}
			}
			for j < n && asciiIdentTable[buf[j]] != 0 {
				j++
			}
			i = j
			continue
		}
		i++
	}
	return names
}

func skipMaskedSpanIfAny(buf []byte, i, j int) int {
	word := buf[i:j]
	wlen := j - i
	switch word[0] | 0x20 {
	case 'a':
		if (wlen == 9 && eqFoldASCIILower(word, "abouttext")) ||
			(wlen == 10 && eqFoldASCIILower(word, "abouttitle")) ||
			(wlen == 11 && eqFoldASCIILower(word, "abouttextml")) ||
			(wlen == 12 && eqFoldASCIILower(word, "abouttitleml")) ||
			(wlen == 21 && eqFoldASCIILower(word, "additionalsearchterms")) ||
			(wlen == 23 && eqFoldASCIILower(word, "additionalsearchtermsml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'c':
		if (wlen == 7 && eqFoldASCIILower(word, "caption")) ||
			(wlen == 9 && eqFoldASCIILower(word, "captionml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'd':
		if (wlen == 11 && eqFoldASCIILower(word, "description")) ||
			(wlen == 13 && eqFoldASCIILower(word, "descriptionml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'i':
		if (wlen == 17 && eqFoldASCIILower(word, "instructionaltext")) ||
			(wlen == 19 && eqFoldASCIILower(word, "instructionaltextml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'o':
		if (wlen == 12 && eqFoldASCIILower(word, "optionstring")) ||
			(wlen == 13 && eqFoldASCIILower(word, "optioncaption")) ||
			(wlen == 15 && eqFoldASCIILower(word, "optioncaptionml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'p':
		if (wlen == 24 && eqFoldASCIILower(word, "promotedactioncategories")) ||
			(wlen == 26 && eqFoldASCIILower(word, "promotedactioncategoriesml")) {
			return skipProseOnly(buf, i, j)
		}
	case 'r':
		if (wlen == 20 && eqFoldASCIILower(word, "requestfilterheading")) ||
			(wlen == 22 && eqFoldASCIILower(word, "requestfilterheadingml")) {
			return skipProseOnly(buf, i, j)
		}
	case 't':
		if (wlen == 7 && eqFoldASCIILower(word, "tooltip")) ||
			(wlen == 9 && eqFoldASCIILower(word, "tooltipml")) {
			return skipProseOnly(buf, i, j)
		}
		if wlen == 9 && eqFoldASCIILower(word, "textconst") {
			return skipToSemicolonBytes(buf, j)
		}
		if wlen == 9 && eqFoldASCIILower(word, "tabledata") {
			return tableDataSpanEndBytes(buf, j)
		}
	}
	return i
}

func skipProseOnly(buf []byte, i, end int) int {
	j := skipHSpaceBytes(buf, end)
	if j >= len(buf) || buf[j] != '=' {
		return i
	}
	return skipProseValueBytes(buf, j+1)
}

func readSourceTableBytes(s []byte, i int) (string, int, bool) {
	name, next, ok := readSourceTableNameBytes(s, i)
	if !ok {
		return "", i, false
	}
	j := skipHSpaceBytes(s, next)
	if j+1 >= len(s) || s[j] != ':' || s[j+1] != ':' {
		return "", i, false
	}
	return name, j + 2, true
}

func readSourceTableNameBytes(s []byte, i int) (string, int, bool) {
	i = skipSpaceBytes(s, i)
	if i >= len(s) {
		return "", i, false
	}
	if s[i] == '"' {
		name, next, ok := readQuotedBytes(s, i)
		if !ok || name == "" {
			return "", i, false
		}
		return name, next, true
	}
	if s[i] == '<' {
		rel := bytes.IndexByte(s[i+1:], '>')
		if rel < 0 {
			return "", i, false
		}
		next := i + 1 + rel + 1
		name := strings.TrimSpace(string(s[i:next]))
		if name == "<>" {
			return "", i, false
		}
		return name, next, true
	}
	start := i
	end := i
	for {
		next, ok := skipObjectNameBytes(s, i)
		if !ok {
			return "", start, false
		}
		end = next
		j := skipHSpaceBytes(s, next)
		if j >= len(s) || s[j] == ';' || s[j] == '}' || s[j] == '\n' || s[j] == '\r' || (j+1 < len(s) && s[j] == ':' && s[j+1] == ':') {
			return strings.TrimSpace(string(s[start:end])), end, true
		}
		if isASCIILetter(s[j]) {
			i = j
			continue
		}
		return strings.TrimSpace(string(s[start:end])), end, true
	}
}

func skipSourceFieldBytes(s []byte, i int) int {
	for i < len(s) {
		switch s[i] {
		case '"':
			ni, ok := skipQuotedBytes(s, i)
			if !ok || ni <= i {
				return i
			}
			i = ni
		case ';', '}', '\n', '\r':
			return i
		default:
			i++
		}
	}
	return i
}

// tryEventAfter matches [EventSubscriber(ObjectType::Codeunit, 80, ...)].
// The symbolic form ObjectType::Codeunit, CODEUNIT::"Sales-Post" is left for
// trySymbolAfter. Tables use ObjectType::Table; the name form uses DATABASE::.
func tryEventAfter(s []byte, i, end int, c *refCollector) (int, bool) {
	j := skipSpaceBytes(s, end)
	if j+1 >= len(s) || s[j] != ':' || s[j+1] != ':' {
		return i, false
	}
	j = skipSpaceBytes(s, j+2)
	typeStart := j
	j, ok := skipIdentBytes(s, j)
	if !ok {
		return i, false
	}
	typeEnd := j
	j = skipSpaceBytes(s, j)
	if j >= len(s) || s[j] != ',' {
		return i, false
	}
	j = skipSpaceBytes(s, j+1)
	id, next, ok := readIntBytes(s, j)
	if !ok {
		return i, false
	}
	prefix, ok := PrefixForType(string(s[typeStart:typeEnd]))
	if !ok {
		return i, false
	}
	c.add(Ref{Prefix: prefix, ID: id, Numeric: true})
	return next, true
}

func tryTableNoAfter(s []byte, i, end int, c *refCollector) (int, bool) {
	j := skipHSpaceBytes(s, end)
	if j >= len(s) || s[j] != '=' {
		return i, false
	}
	j = skipHSpaceBytes(s, j+1)
	id, next, ok := readIntBytes(s, j)
	if !ok {
		return i, false
	}
	c.add(Ref{Prefix: "t", ID: id, Numeric: true})
	return next, true
}

func tryRelationAfter(s []byte, i, end int, c *refCollector) (int, bool) {
	j := skipSpaceBytes(s, end)
	if j >= len(s) || s[j] != '=' {
		return i, false
	}
	val, endVal := readRelationValueBytes(s, j+1)
	parseTableRelationBytes(val, c)
	return endVal, true
}

func tryTypedMatch(s []byte, i, end int, prefix string, numberOnly bool, c *refCollector) (int, bool) {
	numeric, id, name, next, ok := readRefTargetBytes(s, end)
	if !ok {
		return i, false
	}
	if numberOnly && !numeric {
		return i, false
	}
	// A number or a quoted name is a reference. An unquoted name is a reference
	// only in a declaration (`: Record Customer` or `: TEMPORARY Record Customer`).
	// That skips field names such as "Record ID", control names such as
	// "Name=Page Time Sheet", and option values such as "::Codeunit THEN".
	if !numeric && name != "" && !quotedAtBytes(s, end) && !unquotedTypeNameAllowedBytes(s, i) {
		return i, false
	}
	if numeric {
		c.add(Ref{Prefix: prefix, ID: id, Numeric: true})
	} else {
		c.add(Ref{Prefix: prefix, Name: name})
	}
	return next, true
}

func quotedAtBytes(s []byte, i int) bool {
	i = skipHSpaceBytes(s, i)
	return i < len(s) && s[i] == '"'
}

func unquotedTypeNameAllowedBytes(s []byte, keywordStart int) bool {
	j := keywordStart
	for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t' || s[j-1] == '\r') {
		j--
	}
	if j >= 2 && s[j-1] == ':' && s[j-2] == ':' {
		return false
	}
	if j > 0 && s[j-1] == ':' {
		return true
	}
	wordEnd := j
	for j > 0 {
		prev := s[j-1]
		if prev < utf8.RuneSelf {
			if asciiIdentTable[prev] == 0 {
				break
			}
			j--
			continue
		}
		r, size := utf8.DecodeLastRune(s[:j])
		if !isIdentCont(r) {
			break
		}
		j -= size
	}
	return wordEnd-j == 9 && eqFoldASCIIBytes(s[j:wordEnd], "temporary")
}

func addTargetBytes(s []byte, i int, prefix string, numberOnly bool, c *refCollector) (int, bool) {
	numeric, id, name, next, ok := readRefTargetBytes(s, i)
	if !ok {
		return i, false
	}
	if numberOnly && !numeric {
		return i, false
	}
	if numeric {
		c.add(Ref{Prefix: prefix, ID: id, Numeric: true})
	} else {
		c.add(Ref{Prefix: prefix, Name: name})
	}
	return next, true
}

// parseTableRelationBytes reads targets from a TableRelation value, including
// IF / ELSE chains. CONST values inside conditions are not targets.
// WHERE filters are skipped. The table is the name before the field dot:
// Customer.No. and "Sales Header"."No.".
func parseTableRelationBytes(val []byte, c *refCollector) {
	i := 0
	for guard := 0; guard < 10000 && i < len(val); guard++ {
		start := i
		i = skipSpaceBytes(val, i)
		if i >= len(val) {
			return
		}
		if next, ok := keywordEndBytes(val, i, "if", false); ok {
			i = skipSpaceBytes(val, next)
			if i < len(val) && val[i] == '(' {
				i = skipBalancedBytes(val, i)
			}
			if i == start {
				return
			}
			continue
		}
		numeric, id, name, next, ok := readRefTargetBytes(val, i)
		if !ok {
			return
		}
		if numeric {
			c.add(Ref{Prefix: "t", ID: id, Numeric: true})
		} else {
			c.add(Ref{Prefix: "t", Name: name})
		}
		i = skipSpaceBytes(val, next)
		if i < len(val) && val[i] == '.' {
			i = skipFieldBytes(val, i+1)
			i = skipSpaceBytes(val, i)
		}
		if next, ok := keywordEndBytes(val, i, "where", false); ok {
			i = skipSpaceBytes(val, next)
			if i < len(val) && val[i] == '(' {
				i = skipBalancedBytes(val, i)
			}
			i = skipSpaceBytes(val, i)
		}
		if next, ok := keywordEndBytes(val, i, "else", false); ok {
			i = next
			continue
		}
		return
	}
}

func readRelationValueBytes(s []byte, i int) ([]byte, int) {
	start := i
	depth := 0
	for i < len(s) {
		switch s[i] {
		case '"':
			ni, ok := skipQuotedBytes(s, i)
			if !ok || ni <= i {
				return s[start:], len(s)
			}
			i = ni
		case '(':
			depth++
			i++
		case ')':
			if depth > 0 {
				depth--
			}
			i++
		case ';', '}':
			if depth == 0 {
				return s[start:i], i
			}
			i++
		default:
			i++
		}
	}
	return s[start:], i
}

func skipFieldBytes(s []byte, i int) int {
	i = skipSpaceBytes(s, i)
	if i >= len(s) {
		return i
	}
	if s[i] == '"' {
		ni, ok := skipQuotedBytes(s, i)
		if !ok || ni <= i {
			return len(s)
		}
		return ni
	}
	ni, ok := skipIdentBytes(s, i)
	if !ok {
		return i
	}
	i = ni
	for i < len(s) && s[i] == '.' {
		j := i + 1
		if j >= len(s) || !isIdentStartAtBytes(s, j) || isRelationKeywordBytes(s, j) {
			return j
		}
		ni, ok = skipIdentBytes(s, j)
		if !ok {
			return j
		}
		i = ni
	}
	return i
}

func isRelationKeywordBytes(s []byte, i int) bool {
	if _, ok := keywordEndBytes(s, i, "else", false); ok {
		return true
	}
	if _, ok := keywordEndBytes(s, i, "where", false); ok {
		return true
	}
	_, ok := keywordEndBytes(s, i, "if", false)
	return ok
}

func skipBalancedBytes(s []byte, i int) int {
	if i >= len(s) || s[i] != '(' {
		return i
	}
	depth := 0
	for i < len(s) {
		switch s[i] {
		case '"':
			ni, ok := skipQuotedBytes(s, i)
			if !ok || ni <= i {
				return len(s)
			}
			i = ni
		case '(':
			depth++
			i++
		case ')':
			depth--
			i++
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

func readRefTargetBytes(s []byte, i int) (numeric bool, id int, name string, next int, ok bool) {
	i = skipHSpaceBytes(s, i)
	if i >= len(s) {
		return false, 0, "", i, false
	}
	if s[i] == '"' {
		name, next, ok = readQuotedBytes(s, i)
		if !ok || name == "" {
			return false, 0, "", i, false
		}
		return false, 0, name, next, true
	}
	if s[i] >= '0' && s[i] <= '9' {
		id, next, ok = readIntBytes(s, i)
		if !ok {
			return false, 0, "", i, false
		}
		return true, id, "", next, true
	}
	next, ok = skipObjectNameBytes(s, i)
	if !ok {
		return false, 0, "", i, false
	}
	return false, 0, string(s[i:next]), next, true
}

// skipObjectNameBytes reads an unquoted object name. '/' and '-' stay inside the
// name so Country/Region and To-do are not split into Country and To.
func skipObjectNameBytes(s []byte, i int) (int, bool) {
	next, ok := skipIdentBytes(s, i)
	if !ok {
		return i, false
	}
	for next < len(s) && (s[next] == '/' || s[next] == '-') {
		after, ok := skipIdentBytes(s, next+1)
		if !ok {
			break
		}
		next = after
	}
	return next, true
}

func skipQuotedBytes(s []byte, i int) (int, bool) {
	if i >= len(s) || s[i] != '"' {
		return i, false
	}
	i++
	for i < len(s) {
		rel := bytes.IndexByte(s[i:], '"')
		if rel < 0 {
			return len(s), false
		}
		i += rel
		if i+1 < len(s) && s[i+1] == '"' {
			i += 2
			continue
		}
		return i + 1, true
	}
	return i, false
}

func readQuotedBytes(s []byte, i int) (string, int, bool) {
	if i >= len(s) || s[i] != '"' {
		return "", i, false
	}
	start := i + 1
	rel := bytes.IndexByte(s[start:], '"')
	if rel < 0 {
		return "", len(s), false
	}
	pos := start + rel
	// Fast path: no doubled quotes inside the quoted identifier.
	if pos+1 >= len(s) || s[pos+1] != '"' {
		return string(bytes.TrimSpace(s[start:pos])), pos + 1, true
	}
	var b strings.Builder
	b.Write(s[start:pos])
	b.WriteByte('"')
	i = pos + 2
	for i < len(s) {
		rel = bytes.IndexByte(s[i:], '"')
		if rel < 0 {
			return "", len(s), false
		}
		b.Write(s[i : i+rel])
		i += rel
		if i+1 < len(s) && s[i+1] == '"' {
			b.WriteByte('"')
			i += 2
			continue
		}
		return strings.TrimSpace(b.String()), i + 1, true
	}
	return "", i, false
}

func skipIdentBytes(s []byte, i int) (int, bool) {
	if i >= len(s) {
		return i, false
	}
	c := s[i]
	if c < utf8.RuneSelf {
		if asciiIdentTable[c] != 1 && c != '_' {
			return i, false
		}
		i++
	} else {
		r, size := utf8.DecodeRune(s[i:])
		if !isIdentStart(r) {
			return i, false
		}
		i += size
	}
	for i < len(s) {
		c = s[i]
		if c < utf8.RuneSelf {
			if asciiIdentTable[c] == 0 {
				break
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(s[i:])
		if !isIdentCont(r) {
			break
		}
		i += size
	}
	return i, true
}

func readIntBytes(s []byte, i int) (int, int, bool) {
	if i >= len(s) || s[i] < '0' || s[i] > '9' {
		return 0, i, false
	}
	j := i
	n := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		if j-i >= 18 {
			// Fall back to strconv.Atoi for overflow checking on huge digit runs.
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			v, err := strconv.Atoi(string(s[i:j]))
			if err != nil {
				return 0, i, false
			}
			return v, j, true
		}
		n = n*10 + int(s[j]-'0')
		j++
	}
	return n, j, true
}

func keywordEndBytes(s []byte, i int, lowerKW string, allowDigit bool) (int, bool) {
	n := len(lowerKW)
	if i+n > len(s) || !atWordStartBytes(s, i) || !eqFoldASCIIBytes(s[i:i+n], lowerKW) {
		return i, false
	}
	end := i + n
	if end >= len(s) {
		return end, true
	}
	c := s[end]
	if c < utf8.RuneSelf {
		if c >= '0' && c <= '9' {
			if allowDigit {
				return end, true
			}
			return i, false
		}
		if asciiIdentTable[c] != 0 {
			return i, false
		}
		return end, true
	}
	r, _ := utf8.DecodeRune(s[end:])
	if unicode.IsDigit(r) {
		if allowDigit {
			return end, true
		}
		return i, false
	}
	if isIdentCont(r) {
		return i, false
	}
	return end, true
}

// eqFoldASCIILower compares an ASCII-letter slice b against a same-length lowercase ASCII literal.
func eqFoldASCIILower(b []byte, lower string) bool {
	for i := 0; i < len(lower); i++ {
		if (b[i] | 0x20) != lower[i] {
			return false
		}
	}
	return true
}

// eqFoldASCIIBytes compares b against a same-length lowercase ASCII string (which may contain non-letters).
func eqFoldASCIIBytes(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		a := b[i]
		c := lower[i]
		if a == c {
			continue
		}
		if a >= 'A' && a <= 'Z' && a+('a'-'A') == c {
			continue
		}
		return false
	}
	return true
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func atWordStartBytes(s []byte, i int) bool {
	if i <= 0 {
		return true
	}
	prev := s[i-1]
	if prev < utf8.RuneSelf {
		return asciiIdentTable[prev] == 0
	}
	r, _ := utf8.DecodeLastRune(s[:i])
	return !isIdentCont(r)
}

func isIdentStartAtBytes(s []byte, i int) bool {
	if i >= len(s) {
		return false
	}
	if s[i] < utf8.RuneSelf {
		return asciiIdentTable[s[i]] == 1 || s[i] == '_'
	}
	r, _ := utf8.DecodeRune(s[i:])
	return isIdentStart(r)
}

func isIdentStart(r rune) bool {
	return r == '_' || unicode.IsLetter(r)
}

func isIdentCont(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func skipSpaceBytes(s []byte, i int) int {
	for i < len(s) {
		c := s[i]
		if c < utf8.RuneSelf {
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
				i++
				continue
			}
			return i
		}
		r, size := utf8.DecodeRune(s[i:])
		if !unicode.IsSpace(r) {
			return i
		}
		i += size
	}
	return i
}

func skipHSpaceBytes(s []byte, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}
