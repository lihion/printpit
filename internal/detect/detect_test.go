package detect

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/printpit/printpit/internal/printer"
)

func TestLanguage(t *testing.T) {
	cas := []struct {
		name     string
		head     string
		declared string
		want     printer.Language
	}{
		{"pdf", "%PDF-1.7", "", printer.LangPDF},
		{"postscript", "%!PS-Adobe-3.0", "", printer.LangPostScript},
		{"pjl pcl", "\x1b%-12345X@PJL ENTER LANGUAGE=PCL\r\n", "", printer.LangPCL},
		{"pjl pclxl", "\x1b%-12345X@PJL ENTER LANGUAGE=PCLXL\r\n", "", printer.LangPCL},
		{"pjl postscript", "\x1b%-12345X@PJL ENTER LANGUAGE=POSTSCRIPT\r\n%!PS", "", printer.LangPostScript},
		{"pjl puis pdf", "\x1b%-12345X@PJL SET COPIES=1\r\n%PDF-1.4", "", printer.LangPDF},
		{"pcl", "\x1bE\x1b&l0O", "", printer.LangPCL},
		{"pwg", "RaS2\x00\x00", "", printer.LangPWGRaster},
		{"urf", "UNIRAST\x00", "", printer.LangURF},
		{"zpl", "  \r\n^XA^FO50,50^FDok^FS^XZ", "", printer.LangZPL},
		{"zpl tilde", "~HS", "", printer.LangZPL},
		{"epl", "\nN\nA50,0,0,1,1,1,N,\"x\"\nP1\n", "", printer.LangEPL},
		{"escpos", "\x1b@Bonjour\n", "", printer.LangESCPOS},
		{"text", "Bonjour\nle monde\n", "", printer.LangText},
		{"binary", "\x00\xff\x10\x80\x81", "", printer.LangBinary},
		{"declared zpl", "\x01\x02\x03", "application/vnd.zebra-zpl", printer.LangZPL},
		{"declared text params", "\x01\x02\x03", "text/plain; charset=utf-8", printer.LangText},
		{"declared raw sans info", "\x00\xff\x10", "application/vnd.cups-raw", printer.LangBinary},
		{"signature gagne", "%PDF-1.7", "application/vnd.zebra-zpl", printer.LangPDF},
		{"vide", "", "", printer.LangText},
	}
	for _, c := range cas {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, Language([]byte(c.head), c.declared))
		})
	}
}

func TestZPLLabels(t *testing.T) {
	assert.Equal(t, 4, ZPLLabels([]byte("^XA^XZ^XA^PQ3^XZ")))
	assert.Equal(t, 0, ZPLLabels([]byte("rien")))
	assert.Equal(t, 1, ZPLLabels([]byte("^XA^PQ0^XZ")))
}

func TestOnlyStatusQueries(t *testing.T) {
	assert.True(t, OnlyStatusQueries([]byte("~HS\r\n~HQES"), printer.KindLabel))
	assert.False(t, OnlyStatusQueries([]byte("~HS^XA^XZ"), printer.KindLabel))
	assert.True(t, OnlyStatusQueries([]byte("\x10\x04\x01\x1da\x01"), printer.KindReceipt))
	assert.False(t, OnlyStatusQueries([]byte("\x10\x04\x01Hello"), printer.KindReceipt))
	assert.False(t, OnlyStatusQueries([]byte("~HS"), printer.KindDocument))
	assert.True(t, OnlyStatusQueries(nil, printer.KindDocument))
}
