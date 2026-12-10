package nav

import (
	"encoding/binary"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// prefixLetters are the filename prefixes accepted as NAV object types.
const prefixLetters = "cdfmprqtx"

// objectType is one entry in the prefix table.
// Name is the OBJECT header word. Symbol is the C/AL :: type used when a
// reference names an object, such as DATABASE::"Customer" or CODEUNIT::"Post".
type objectType struct {
	Prefix string
	Name   string
	Symbol string
}

var objectTypes = []objectType{
	{Prefix: "c", Name: "Codeunit", Symbol: "CODEUNIT"},
	{Prefix: "d", Name: "Dataport", Symbol: "DATAPORT"},
	{Prefix: "f", Name: "Form", Symbol: "FORM"},
	{Prefix: "m", Name: "MenuSuite"},
	{Prefix: "p", Name: "Page", Symbol: "PAGE"},
	{Prefix: "q", Name: "Query", Symbol: "QUERY"},
	{Prefix: "r", Name: "Report", Symbol: "REPORT"},
	{Prefix: "t", Name: "Table", Symbol: "DATABASE"},
	{Prefix: "x", Name: "XMLport", Symbol: "XMLPORT"},
}

// FileName is an object text file named "{prefix}{id} - {name}.txt".
type FileName struct {
	Key    string
	Prefix string
	ID     int
	Name   string
}

// ObjectHeader is the OBJECT line at the top of an object text file.
type ObjectHeader struct {
	TypeName string
	ID       int
	Name     string
}

func prefixByte(b byte) (string, bool) {
	switch b {
	case 'c', 'C':
		return "c", true
	case 'd', 'D':
		return "d", true
	case 'f', 'F':
		return "f", true
	case 'm', 'M':
		return "m", true
	case 'p', 'P':
		return "p", true
	case 'q', 'Q':
		return "q", true
	case 'r', 'R':
		return "r", true
	case 't', 'T':
		return "t", true
	case 'x', 'X':
		return "x", true
	default:
		return "", false
	}
}

func isRE2Space(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r'
}

// TypeName returns the OBJECT header word for a filename prefix.
func TypeName(prefix string) (string, bool) {
	if len(prefix) != 1 {
		prefix = strings.TrimSpace(prefix)
		if len(prefix) != 1 {
			return "", false
		}
	}
	switch prefix[0] {
	case 'c', 'C':
		return "Codeunit", true
	case 'd', 'D':
		return "Dataport", true
	case 'f', 'F':
		return "Form", true
	case 'm', 'M':
		return "MenuSuite", true
	case 'p', 'P':
		return "Page", true
	case 'q', 'Q':
		return "Query", true
	case 'r', 'R':
		return "Report", true
	case 't', 'T':
		return "Table", true
	case 'x', 'X':
		return "XMLport", true
	default:
		return "", false
	}
}

// PrefixForType maps a filename prefix, an OBJECT type name, or a C/AL ::
// symbol onto the filename prefix. Matching is case-insensitive.
func PrefixForType(typeOrPrefix string) (string, bool) {
	if len(typeOrPrefix) == 1 {
		return prefixByte(typeOrPrefix[0])
	}
	s := strings.TrimSpace(typeOrPrefix)
	if s == "" {
		return "", false
	}
	if len(s) == 1 {
		return prefixByte(s[0])
	}
	for _, typ := range objectTypes {
		if strings.EqualFold(typ.Name, s) || (typ.Symbol != "" && strings.EqualFold(typ.Symbol, s)) {
			return typ.Prefix, true
		}
	}
	return "", false
}

// ParseFileName accepts "{prefix}{id} - {name}.txt".
// The name is everything after the first hyphen, so it may contain hyphens.
func ParseFileName(name string) (FileName, bool) {
	n := len(name)
	if n < 8 {
		return FileName{}, false
	}
	if name[n-4] != '.' ||
		(name[n-3] != 't' && name[n-3] != 'T') ||
		(name[n-2] != 'x' && name[n-2] != 'X') ||
		(name[n-1] != 't' && name[n-1] != 'T') {
		return FileName{}, false
	}
	prefix, ok := prefixByte(name[0])
	if !ok {
		return FileName{}, false
	}
	end := n - 4
	i := 1
	idStart := i
	for i < end && name[i] >= '0' && name[i] <= '9' {
		i++
	}
	if i == idStart {
		return FileName{}, false
	}
	id, err := strconv.Atoi(name[idStart:i])
	if err != nil {
		return FileName{}, false
	}
	for i < end && isRE2Space(name[i]) {
		i++
	}
	if i >= end || name[i] != '-' {
		return FileName{}, false
	}
	i++
	for i < end && isRE2Space(name[i]) {
		i++
	}
	if i >= end {
		return FileName{}, false
	}
	rest := name[i:end]
	if strings.IndexByte(rest, '\n') >= 0 {
		return FileName{}, false
	}
	objectName := strings.TrimSpace(rest)
	if objectName == "" {
		return FileName{}, false
	}
	return FileName{
		Key:    prefix + strconv.Itoa(id),
		Prefix: prefix,
		ID:     id,
		Name:   objectName,
	}, true
}

// ParseObjectHeader reads one OBJECT line. The name is either the rest of the
// line or a quoted identifier:
//
//	OBJECT Codeunit 50001 Exchange Management
//	OBJECT Codeunit 50001 "Exchange Management"
func ParseObjectHeader(line string) (ObjectHeader, bool) {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
	n := len(line)
	if n < 10 {
		return ObjectHeader{}, false
	}
	if !eqFoldASCIIString(line[:6], "OBJECT") || !isRE2Space(line[6]) {
		return ObjectHeader{}, false
	}
	i := 7
	for i < n && isRE2Space(line[i]) {
		i++
	}
	typeStart := i
	for i < n && isASCIILetter(line[i]) {
		i++
	}
	if i == typeStart || i >= n || !isRE2Space(line[i]) {
		return ObjectHeader{}, false
	}
	typeName := line[typeStart:i]
	for i < n && isRE2Space(line[i]) {
		i++
	}
	idStart := i
	for i < n && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == idStart || i >= n || !isRE2Space(line[i]) {
		return ObjectHeader{}, false
	}
	id, err := strconv.Atoi(line[idStart:i])
	if err != nil {
		return ObjectHeader{}, false
	}
	for i < n && isRE2Space(line[i]) {
		i++
	}
	if i >= n {
		return ObjectHeader{}, false
	}
	rawName := line[i:]
	if strings.IndexByte(rawName, '\n') >= 0 {
		return ObjectHeader{}, false
	}
	name, ok := parseObjectName(rawName)
	if !ok {
		return ObjectHeader{}, false
	}
	return ObjectHeader{TypeName: typeName, ID: id, Name: name}, true
}

func eqFoldASCIIString(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca := a[i]
		cb := b[i]
		if ca == cb {
			continue
		}
		if (ca|0x20) == (cb|0x20) && ((ca|0x20) >= 'a' && (ca|0x20) <= 'z') {
			continue
		}
		return false
	}
	return true
}

// parseObjectName returns the header name. A leading quote selects the quoted
// form, where a doubled quote is one literal quote.
func parseObjectName(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if raw[0] != '"' {
		return raw, true
	}
	var b strings.Builder
	for i := 1; i < len(raw); i++ {
		if raw[i] != '"' {
			b.WriteByte(raw[i])
			continue
		}
		if i+1 < len(raw) && raw[i+1] == '"' {
			b.WriteByte('"')
			i++
			continue
		}
		if strings.TrimSpace(raw[i+1:]) != "" {
			return "", false
		}
		name := strings.TrimSpace(b.String())
		if name == "" {
			return "", false
		}
		return name, true
	}
	return "", false
}

// DecodeText interprets object file bytes. A UTF-8 or UTF-16 BOM selects that
// encoding. When the bytes are not valid UTF-8, they are read as Windows-1252.
func DecodeText(b []byte) string {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		b = b[3:]
	} else if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		return decodeUTF16(b[2:], binary.LittleEndian)
	} else if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		return decodeUTF16(b[2:], binary.BigEndian)
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return string(decodeWindows1252Bytes(b, nil))
}

// decodeTextBytes decodes object file bytes to UTF-8 without copying valid UTF-8.
// When conversion is needed (UTF-16 or Windows-1252), it writes into scratch and
// returns the resulting slice (which may reallocate scratch).
func decodeTextBytes(b []byte, scratch []byte) ([]byte, []byte) {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		b = b[3:]
	} else if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		out := decodeUTF16Bytes(b[2:], binary.LittleEndian, scratch)
		return out, out
	} else if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		out := decodeUTF16Bytes(b[2:], binary.BigEndian, scratch)
		return out, out
	}
	if utf8.Valid(b) {
		return b, scratch
	}
	out := decodeWindows1252Bytes(b, scratch)
	return out, out
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	return string(decodeUTF16Bytes(b, order, nil))
}

func decodeUTF16Bytes(b []byte, order binary.ByteOrder, dst []byte) []byte {
	if len(b)%2 == 1 {
		b = b[:len(b)-1]
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}
	runes := utf16.Decode(units)
	if cap(dst) < len(runes) {
		dst = make([]byte, 0, len(runes))
	} else {
		dst = dst[:0]
	}
	for _, r := range runes {
		dst = utf8.AppendRune(dst, r)
	}
	return dst
}

// windows1252 maps bytes 0x80-0x9F. Undefined bytes keep the corresponding
// Unicode control character.
var windows1252 = [32]rune{
	'€', '\u0081', '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', '\u008d', 'Ž', '\u008f',
	'\u0090', '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', '\u009d', 'ž', 'Ÿ',
}

func decodeWindows1252Bytes(b []byte, dst []byte) []byte {
	if cap(dst) < len(b) {
		dst = make([]byte, 0, len(b)+len(b)/8)
	} else {
		dst = dst[:0]
	}
	for _, c := range b {
		if c < 0x80 {
			dst = append(dst, c)
			continue
		}
		if c <= 0x9F {
			dst = utf8.AppendRune(dst, windows1252[c-0x80])
			continue
		}
		dst = utf8.AppendRune(dst, rune(c))
	}
	return dst
}
