package security_test

import (
	"bytes"
	"compress/zlib"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/supportapplibs/go-lib/security"
)

func zlibBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	_, err := w.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func TestFindPDFActiveContent(t *testing.T) {
	objStm := append([]byte("1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode >>\nstream\n"),
		zlibBytes(t, "5 0 << /S /JavaScript /JS (app.alert(1)) >>")...)
	objStm = append(objStm, []byte("\nendstream\nendobj\n")...)

	tests := []struct {
		name string
		pdf  []byte
		want []string
	}{
		{"bersih", []byte("%PDF-1.7\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n%%EOF"), []string{}},
		{"javascript", []byte("%PDF-1.7\n1 0 obj\n<< /OpenAction << /S /JavaScript /JS (x) >> >>\nendobj"), []string{"JS", "JavaScript", "OpenAction"}},
		{"nama di-escape hex", []byte("%PDF-1.7\n<< /J#61vaScr#69pt (x) /L#61unch 1 >>"), []string{"JavaScript", "Launch"}},
		{"teks di string literal diabaikan", []byte("%PDF-1.7\n<< /Title (/JavaScript /OpenAction \\) /Launch) >>"), []string{}},
		{"teks di komentar diabaikan", []byte("%PDF-1.7\n% /JavaScript /Launch\n<< /Type /Catalog >>"), []string{}},
		{"hex string diabaikan", []byte("%PDF-1.7\n<< /X <2F4A53> >>"), []string{}},
		{"body stream biner diabaikan", []byte("%PDF-1.7\n1 0 obj\n<< /Length 20 >>\nstream\n/JS /AA /Launch \nendstream\nendobj"), []string{}},
		{"embedded file", []byte("%PDF-1.7\n<< /Type /EmbeddedFile >>"), []string{"EmbeddedFile"}},
		{"nama berawalan sama tidak cocok", []byte("%PDF-1.7\n<< /JSON 1 /AAA 2 /Launcher 3 >>"), []string{}},
		{"go-to remote dan embedded", []byte("%PDF-1.7\n<< /S /GoToR >> << /S /GoToE >>"), []string{"GoToE", "GoToR"}},
		{"tautan URI diizinkan", []byte("%PDF-1.7\n<< /S /URI /URI (https://example.com) >>"), []string{}},
		{"multimedia", []byte("%PDF-1.7\n<< /S /Rendition >> << /S /Movie >> << /S /Sound >>"), []string{"Movie", "Rendition", "Sound"}},
		{"terenkripsi", []byte("%PDF-1.7\ntrailer << /Encrypt 9 0 R >>"), []string{"Encrypt"}},
		{"disembunyikan di ObjStm", objStm, []string{"JS", "JavaScript"}},
		{"ObjStm filter tak didukung", []byte("1 0 obj\n<< /Type /ObjStm /Filter /LZWDecode >>\nstream\nxx\nendstream"), []string{"ObjStm(undecodable)"}},
		{"ObjStm flate rusak", []byte("1 0 obj\n<< /Type /ObjStm /Filter /FlateDecode >>\nstream\nbukan-zlib\nendstream"), []string{"ObjStm(undecodable)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, security.FindPDFActiveContent(tt.pdf))
		})
	}
}

func TestValidatePDFNoActiveContent(t *testing.T) {
	assert.NoError(t, security.ValidatePDFNoActiveContent([]byte("%PDF-1.7\n<< /Type /Catalog >>")))

	err := security.ValidatePDFNoActiveContent([]byte("%PDF-1.7\n<< /AA << >> /Launch 1 >>"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, security.ErrPDFActiveContent))
	assert.Contains(t, err.Error(), "AA")
	assert.Contains(t, err.Error(), "Launch")
}
