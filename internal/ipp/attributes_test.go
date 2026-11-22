package ipp

import (
	"testing"

	"github.com/OpenPrinting/goipp"
	"github.com/printpit/printpit/internal/printer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func preset(t *testing.T, id string) printer.Printer {
	t.Helper()
	for _, p := range printer.Presets() {
		if p.ID == id {
			pr := p.Printer
			pr.Slug = id
			pr.UUID = printer.ConfigUUID(id)
			return pr
		}
	}
	t.Fatalf("preset %s introuvable", id)
	return printer.Printer{}
}

func info(p printer.Printer) PrinterInfo {
	return PrinterInfo{
		Printer:  p,
		URIs:     []string{"ipp://h:631/ipp/print/" + p.Slug, "ipps://h:631/ipp/print/" + p.Slug},
		AdminURL: "http://h:8631/",
		State:    3,
	}
}

func find(attrs goipp.Attributes, name string) *goipp.Attribute {
	for i := range attrs {
		if attrs[i].Name == name {
			return &attrs[i]
		}
	}
	return nil
}

func strs(t *testing.T, attrs goipp.Attributes, name string) []string {
	t.Helper()
	a := find(attrs, name)
	require.NotNil(t, a, name)
	var out []string
	for _, v := range a.Values {
		out = append(out, v.V.String())
	}
	return out
}

func colInts(c goipp.Collection, name string) goipp.Value {
	for _, a := range c {
		if a.Name == name {
			return a.Values[0].V
		}
	}
	return nil
}

func TestOfficeA4Attributes(t *testing.T) {
	p := preset(t, "office-a4")
	attrs := PrinterAttributes(info(p), nil)
	assert.Equal(t, []string{"HP LaserJet Pro M479fdw"}, strs(t, attrs, "printer-make-and-model"))
	assert.Contains(t, strs(t, attrs, "sides-supported"), "two-sided-long-edge")
	urf := strs(t, attrs, "urf-supported")
	assert.Contains(t, urf, "SRGB24")
	assert.Contains(t, urf, "RS300-600")
	assert.Contains(t, urf, "DM1")
	assert.Contains(t, strs(t, attrs, "media-supported"), "iso_a4_210x297mm")
	assert.Equal(t, []string{"urn:uuid:" + p.UUID}, strs(t, attrs, "printer-uuid"))
	assert.Equal(t, []string{"auto"}, strs(t, attrs, "print-color-mode-default"))
	assert.Equal(t, []string{"ipp://h:631/ipp/print/office-a4", "ipps://h:631/ipp/print/office-a4"}, strs(t, attrs, "printer-uri-supported"))
	assert.Equal(t, []string{"none", "tls"}, strs(t, attrs, "uri-security-supported"))
	// tri déterministe
	for i := 1; i < len(attrs); i++ {
		assert.Less(t, attrs[i-1].Name, attrs[i].Name)
	}
	// tous les attributs doivent s'encoder
	msg := goipp.NewResponse(goipp.MakeVersion(2, 0), goipp.StatusOk, 1)
	msg.Printer = attrs
	_, err := msg.EncodeBytes()
	require.NoError(t, err)
}

func TestLabelMediaCol(t *testing.T) {
	col := MediaCol(printer.Media{Name: "oe_4x6-label_4x6in", WidthMM: 101.6, HeightMM: 152.4})
	size := colInts(col, "media-size").(goipp.Collection)
	assert.Equal(t, goipp.Integer(10160), colInts(size, "x-dimension"))
	assert.Equal(t, goipp.Integer(15240), colInts(size, "y-dimension"))
	for _, m := range []string{"media-bottom-margin", "media-left-margin", "media-right-margin", "media-top-margin"} {
		assert.Equal(t, goipp.Integer(0), colInts(col, m), m)
	}
	assert.Equal(t, goipp.String("labels"), colInts(col, "media-type"))
	a4 := MediaCol(printer.Media{Name: "iso_a4_210x297mm", WidthMM: 210, HeightMM: 297})
	assert.Equal(t, goipp.Integer(423), colInts(a4, "media-top-margin"))
}

func TestRollMedia(t *testing.T) {
	p := preset(t, "epson-tm-t88")
	attrs := PrinterAttributes(info(p), nil)
	db := find(attrs, "media-col-database")
	require.NotNil(t, db)
	size := colInts(db.Values[0].V.(goipp.Collection), "media-size").(goipp.Collection)
	assert.Equal(t, goipp.Integer(8000), colInts(size, "x-dimension"))
	assert.Equal(t, goipp.Range{Lower: 2540, Upper: 327600}, colInts(size, "y-dimension"))
	def := find(attrs, "media-col-default").Values[0].V.(goipp.Collection)
	dsize := colInts(def, "media-size").(goipp.Collection)
	assert.Equal(t, goipp.Integer(327600), colInts(dsize, "y-dimension"))
	assert.Equal(t, goipp.String("main-roll"), colInts(def, "media-source"))
	assert.ElementsMatch(t, []string{"roll_max_80x3276mm", "roll_min_80x25.4mm"}, strs(t, attrs, "media-supported"))
	// support personnalisé
	c := printer.Printer{Media: []printer.Media{{Name: "x", WidthMM: 50, HeightMM: 30}}}
	assert.Equal(t, []string{"custom_50x30mm_50x30mm"}, mediaSupportedNames(c))
}

func TestGetPrinterAttributesGroups(t *testing.T) {
	i := info(preset(t, "office-a4"))
	assert.NotNil(t, find(PrinterAttributes(i, []string{"all"}), "media-col-database"))
	desc := PrinterAttributes(i, []string{"printer-description"})
	assert.Nil(t, find(desc, "media-col-database"))
	assert.NotNil(t, find(desc, "printer-name"))
	one := PrinterAttributes(i, []string{"printer-name", "inconnu"})
	require.Len(t, one, 1)
	assert.Equal(t, "printer-name", one[0].Name)
	jt := PrinterAttributes(i, []string{"job-template"})
	assert.NotNil(t, find(jt, "sides-supported"))
	assert.Nil(t, find(jt, "printer-name"))
	assert.NotNil(t, find(PrinterAttributes(i, []string{"media-col-database"}), "media-col-database"))
}

func TestStateFromFault(t *testing.T) {
	cases := []struct {
		f       *printer.Fault
		state   int
		reasons []string
	}{
		{nil, 3, []string{"none"}},
		{&printer.Fault{Type: printer.FaultOffline}, 5, []string{"offline-report"}},
		{&printer.Fault{Type: printer.FaultPaused}, 5, []string{"paused"}},
		{&printer.Fault{Type: printer.FaultMediaEmpty}, 5, []string{"media-empty-error"}},
		{&printer.Fault{Type: printer.FaultDoorOpen}, 5, []string{"door-open-error"}},
		{&printer.Fault{Type: printer.FaultSlow}, 3, []string{"none"}},
		{&printer.Fault{Type: printer.FaultReject}, 3, []string{"none"}},
		{&printer.Fault{Type: printer.FaultHTTP500}, 3, []string{"none"}},
	}
	for _, c := range cases {
		s, r := StateFromFault(c.f)
		assert.Equal(t, c.state, s)
		assert.Equal(t, c.reasons, r)
	}
}

func TestStatusByName(t *testing.T) {
	for name, code := range map[string]goipp.Status{
		"server-error-busy":                          0x0507,
		"server-error-internal-error":                0x0500,
		"server-error-not-accepting-jobs":            0x0506,
		"client-error-document-format-not-supported": 0x040A,
		"client-error-not-possible":                  0x0404,
		"client-error-bad-request":                   0x0400,
	} {
		s, ok := StatusByName(name)
		assert.True(t, ok, name)
		assert.Equal(t, code, s, name)
	}
	_, ok := StatusByName("nope")
	assert.False(t, ok)
}

func TestDocumentFormatsZebra(t *testing.T) {
	f := DocumentFormats(preset(t, "zebra-zd421-203"))
	assert.Contains(t, f, "application/vnd.zebra-zpl")
	assert.Contains(t, f, "application/vnd.zebra-epl")
	assert.NotContains(t, f, "application/postscript")
	assert.Contains(t, f, "application/pdf")
}

func TestURFString(t *testing.T) {
	assert.Equal(t, "V1.4,W8,SRGB24,CP1,IS1,MT1,RS300-600,DM1", URFString(preset(t, "office-a4")))
	assert.Equal(t, "V1.4,W8,CP1,RS203", URFString(preset(t, "zebra-zd421-203")))
}

func TestURFThreeResolutions(t *testing.T) {
	p := preset(t, "office-a4")
	p.Resolutions = []int{600, 150, 300, 300}
	assert.Equal(t, "V1.4,W8,SRGB24,CP1,IS1,MT1,RS150-300-600,DM1", URFString(p))
}

func TestRound1Attributes(t *testing.T) {
	p := preset(t, "office-a4")
	attrs := PrinterAttributes(info(p), nil)
	ops := find(attrs, "operations-supported")
	var codes []goipp.Value
	for _, v := range ops.Values {
		codes = append(codes, v.V)
	}
	assert.Contains(t, codes, goipp.Integer(0x3B))
	assert.Contains(t, codes, goipp.Integer(0x39))
	assert.Contains(t, codes, goipp.Integer(0x05))
	for _, n := range []string{"media-col-supported", "printer-config-change-time", "printer-state-change-time",
		"printer-current-time", "printer-get-attributes-supported", "which-jobs-supported", "job-ids-supported",
		"multiple-document-handling-supported", "pages-per-minute", "pages-per-minute-color", "color-supported",
		"pdf-versions-supported"} {
		assert.NotNil(t, find(attrs, n), n)
	}
	assert.Nil(t, find(attrs, "printer-icons"))
	assert.Equal(t, []string{"auto", "color", "monochrome"}, strs(t, attrs, "print-color-mode-supported"))
	assert.Equal(t, []string{"true"}, strs(t, attrs, "printer-is-accepting-jobs"))

	z := preset(t, "zebra-zd421-203")
	za := PrinterAttributes(info(z), nil)
	assert.Equal(t, []string{"auto", "monochrome"}, strs(t, za, "print-color-mode-supported"))
	assert.Equal(t, []string{"monochrome"}, strs(t, za, "print-color-mode-default"))
	assert.Nil(t, find(za, "pages-per-minute-color"))
	assert.Equal(t, []string{"10"}, strs(t, za, "pages-per-minute"))
	assert.Equal(t, []string{"main"}, strs(t, za, "media-source-supported"))

	z.Fault = &printer.Fault{Type: printer.FaultOffline}
	assert.Equal(t, []string{"false"}, strs(t, PrinterAttributes(info(z), nil), "printer-is-accepting-jobs"))
}

func TestDeviceID(t *testing.T) {
	p := printer.Printer{Make: "A;B", Model: "C:D", Languages: []printer.Language{printer.LangZPL, printer.LangPDF}}
	assert.Equal(t, "MFG:AB;MDL:CD;CMD:PDF,PWGRaster,URF,ZPL;", deviceID(p))
}
