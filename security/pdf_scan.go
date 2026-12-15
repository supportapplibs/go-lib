package security

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// ErrPDFActiveContent dikembalikan ValidatePDFNoActiveContent bila PDF berisi
// konten aktif atau tidak dapat diperiksa sepenuhnya.
var ErrPDFActiveContent = errors.New("pdf contains active content")

const (
	// maxObjStmInflatedSize membatasi hasil dekompresi satu object stream
	// (perlindungan terhadap zip bomb).
	maxObjStmInflatedSize = 32 << 20

	// pdfObjHeaderWindow batas pencarian kata "obj" ke belakang untuk
	// menemukan dictionary milik sebuah stream.
	pdfObjHeaderWindow = 4096

	findingEncrypted         = "Encrypt"
	findingObjStmUndecodable = "ObjStm(undecodable)"
)

// pdfActiveNames adalah nama (name object) PDF yang menandakan konten aktif.
// Referensi: Didier Stevens, pdfid; ISO 32000-1 (JavaScript, Actions,
// Embedded files, XFA, RichMedia, remote go-to, multimedia).
var pdfActiveNames = map[string]struct{}{
	"JS":            {},
	"JavaScript":    {},
	"OpenAction":    {},
	"AA":            {},
	"Launch":        {},
	"EmbeddedFile":  {},
	"EmbeddedFiles": {},
	"XFA":           {},
	"RichMedia":     {},
	"SubmitForm":    {},
	"ImportData":    {},
	"GoToR":         {},
	"GoToE":         {},
	"Rendition":     {},
	"Movie":         {},
	"Sound":         {},
}

// FindPDFActiveContent memeriksa struktur PDF dan mengembalikan daftar unik
// (terurut) penanda konten aktif yang ditemukan, mis. "JavaScript", "Launch".
//
// Cara kerja:
//   - Pemindai membaca token PDF sungguhan: teks di dalam string literal/hex
//     dan komentar diabaikan, escape nama `#XX` (mis. /J#61vaScript)
//     dinormalisasi sehingga obfuscation sederhana tidak lolos.
//   - Body stream biasa tidak dipindai (menghindari alarm palsu dari data
//     biner), tetapi object stream (/ObjStm) didekompresi dan dipindai karena
//     objek dapat disembunyikan di dalamnya.
//   - PDF terenkripsi (/Encrypt) dan object stream yang tidak bisa didekode
//     ditandai karena isinya tidak dapat diperiksa.
//
// Fungsi ini bukan pengganti antivirus; gunakan sebagai salah satu lapisan.
func FindPDFActiveContent(data []byte) []string {
	found := map[string]struct{}{}
	scanPDFTokens(data, found)

	pos := 0
	for pos < len(data) {
		rel := bytes.Index(data[pos:], []byte("stream"))
		if rel < 0 {
			break
		}
		idx := pos + rel
		bodyStart, ok := pdfStreamBodyStart(data, idx)
		if !ok {
			pos = idx + len("stream")
			continue
		}
		bodyEnd := len(data)
		if e := bytes.Index(data[bodyStart:], []byte("endstream")); e >= 0 {
			bodyEnd = bodyStart + e
		}
		if dict := pdfStreamDict(data, idx); bytes.Contains(dict, []byte("/ObjStm")) {
			scanObjStm(dict, data[bodyStart:bodyEnd], found)
		}
		pos = bodyEnd
	}

	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidatePDFNoActiveContent mengembalikan error yang membungkus
// ErrPDFActiveContent bila FindPDFActiveContent menemukan sesuatu.
func ValidatePDFNoActiveContent(data []byte) error {
	findings := FindPDFActiveContent(data)
	if len(findings) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrPDFActiveContent, strings.Join(findings, ", "))
}

// pdfStreamBodyStart memastikan kata "stream" pada idx adalah keyword stream
// (bukan bagian dari "endstream") dan mengembalikan offset awal body.
func pdfStreamBodyStart(data []byte, idx int) (int, bool) {
	if idx >= 3 && string(data[idx-3:idx]) == "end" {
		return 0, false
	}
	p := idx + len("stream")
	switch {
	case p+1 < len(data) && data[p] == '\r' && data[p+1] == '\n':
		return p + 2, true
	case p < len(data) && (data[p] == '\n' || data[p] == '\r'):
		return p + 1, true
	}
	return 0, false
}

// pdfStreamDict mengambil teks dictionary tepat sebelum keyword stream.
func pdfStreamDict(data []byte, streamIdx int) []byte {
	start := streamIdx - pdfObjHeaderWindow
	if start < 0 {
		start = 0
	}
	window := data[start:streamIdx]
	if i := bytes.LastIndex(window, []byte("obj")); i >= 0 {
		window = window[i+len("obj"):]
	}
	return window
}

func scanObjStm(dict, body []byte, found map[string]struct{}) {
	switch {
	case bytes.Contains(dict, []byte("/Filter")) && !bytes.Contains(dict, []byte("/FlateDecode")):
		found[findingObjStmUndecodable] = struct{}{}
	case bytes.Contains(dict, []byte("/FlateDecode")):
		r, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			found[findingObjStmUndecodable] = struct{}{}
			return
		}
		defer r.Close()
		inflated, err := io.ReadAll(io.LimitReader(r, maxObjStmInflatedSize+1))
		if (err != nil && !errors.Is(err, io.ErrUnexpectedEOF)) || len(inflated) > maxObjStmInflatedSize {
			found[findingObjStmUndecodable] = struct{}{}
			return
		}
		scanPDFTokens(inflated, found)
	default:
		scanPDFTokens(body, found)
	}
}

// scanPDFTokens membaca token PDF dan mencatat name aktif. Body stream
// dilewati; string, hex string, dan komentar diabaikan.
func scanPDFTokens(data []byte, found map[string]struct{}) {
	i := 0
	for i < len(data) {
		switch c := data[i]; {
		case c == '%':
			i = skipPDFComment(data, i)
		case c == '(':
			i = skipPDFLiteralString(data, i)
		case c == '<' && i+1 < len(data) && data[i+1] == '<':
			i += 2
		case c == '<':
			i = skipPDFHexString(data, i)
		case c == '/':
			name, next := readPDFName(data, i+1)
			recordPDFName(name, found)
			i = next
		case c == 's' && bytes.HasPrefix(data[i:], []byte("stream")):
			i = skipPDFStreamBody(data, i)
		default:
			i++
		}
	}
}

func recordPDFName(name string, found map[string]struct{}) {
	if _, ok := pdfActiveNames[name]; ok {
		found[name] = struct{}{}
		return
	}
	if name == findingEncrypted {
		found[findingEncrypted] = struct{}{}
	}
}

func skipPDFComment(data []byte, i int) int {
	for i < len(data) && data[i] != '\n' && data[i] != '\r' {
		i++
	}
	return i
}

func skipPDFLiteralString(data []byte, i int) int {
	depth := 0
	for i < len(data) {
		switch data[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return len(data)
}

func skipPDFHexString(data []byte, i int) int {
	for i < len(data) && data[i] != '>' {
		i++
	}
	return i + 1
}

// skipPDFStreamBody melompati body stream bila keyword stream valid.
func skipPDFStreamBody(data []byte, i int) int {
	if i >= 3 && string(data[i-3:i]) == "end" {
		return i + len("stream")
	}
	start, ok := pdfStreamBodyStart(data, i)
	if !ok {
		return i + len("stream")
	}
	if e := bytes.Index(data[start:], []byte("endstream")); e >= 0 {
		return start + e
	}
	return len(data)
}

func isPDFWhitespace(c byte) bool {
	return c == 0 || c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func isPDFDelimiter(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

// readPDFName membaca name mulai setelah '/', menormalisasi escape #XX.
func readPDFName(data []byte, i int) (string, int) {
	var sb strings.Builder
	for i < len(data) && !isPDFWhitespace(data[i]) && !isPDFDelimiter(data[i]) {
		if data[i] == '#' && i+2 < len(data) {
			hi, ok1 := hexNibble(data[i+1])
			lo, ok2 := hexNibble(data[i+2])
			if ok1 && ok2 {
				sb.WriteByte(hi<<4 | lo)
				i += 3
				continue
			}
		}
		sb.WriteByte(data[i])
		i++
	}
	return sb.String(), i
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
