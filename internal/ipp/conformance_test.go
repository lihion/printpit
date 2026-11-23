package ipp

import (
	"net/http"
	"testing"
	"time"

	"github.com/OpenPrinting/goipp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests reproduisant les échecs de la suite ipptool ipp-everywhere.test.

// RFC 8011 § 4.1.1 : request-id 0 est invalide.
func TestRequestIDZeroRejected(t *testing.T) {
	e := newEnv(t)
	m := newReq(goipp.OpGetPrinterAttributes, "ipp://localhost:631/ipp/print/bureau")
	m.RequestID = 0
	resp, out := send(t, e.printerURL("bureau"), m, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
	assert.Nil(t, find(out.Printer, "printer-uri-supported"))
}

// RFC 8011 § 4.2 : printer-uri est obligatoire.
func TestMissingPrinterURIRejected(t *testing.T) {
	e := newEnv(t)
	m := goipp.NewRequest(goipp.MakeVersion(2, 0), goipp.OpGetPrinterAttributes, 7)
	m.Operation.Add(goipp.MakeAttribute("attributes-charset", goipp.TagCharset, goipp.String("utf-8")))
	m.Operation.Add(goipp.MakeAttribute("attributes-natural-language", goipp.TagLanguage, goipp.String("en")))
	resp, out := send(t, e.printerURL("bureau"), m, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
	assert.Nil(t, find(out.Printer, "printer-uri-supported"))
}

// PWG 5100.12 § 6.2 et PWG 5100.14 § 5.1/5.2 : attributs d'imprimante requis.
func TestEverywhereRequiredAttributes(t *testing.T) {
	p := preset(t, "office-a4")
	attrs := PrinterAttributes(info(p), nil)

	assert.Equal(t, []string{"3"}, strs(t, attrs, "finishings-default"))
	assert.Equal(t, []string{"3"}, strs(t, attrs, "finishings-supported"))
	assert.Equal(t, goipp.TagEnum, find(attrs, "finishings-supported").Values[0].T)
	assert.Contains(t, strs(t, attrs, "document-format-supported"), "image/jpeg")
	assert.Equal(t, []string{"false"}, strs(t, attrs, "preferred-attributes-supported"))
	assert.Equal(t, []string{"document-number", "pages"}, strs(t, attrs, "overrides-supported"))
	assert.Equal(t, []string{"true"}, strs(t, attrs, "page-ranges-supported"))
	assert.Equal(t, []string{"auto"}, strs(t, attrs, "print-content-optimize-default"))
	assert.Equal(t, []string{"auto", "graphic", "photo", "text", "text-and-graphic"}, strs(t, attrs, "print-content-optimize-supported"))
	assert.Equal(t, []string{"auto"}, strs(t, attrs, "print-rendering-intent-default"))
	assert.Equal(t, []string{"auto", "perceptual", "relative", "saturation"}, strs(t, attrs, "print-rendering-intent-supported"))
	assert.Equal(t, goipp.TagText, find(attrs, "printer-organizational-unit").Values[0].T)
	assert.Equal(t, []string{"http://h:8631/"}, strs(t, attrs, "printer-supply-info-uri"))

	for _, n := range []string{"printer-config-change-date-time", "printer-state-change-date-time"} {
		a := find(attrs, n)
		require.NotNil(t, a, n)
		assert.Equal(t, goipp.TagDateTime, a.Values[0].T, n)
	}

	// Couleur : un toner par couleur, descriptions en nombre égal.
	sa := find(attrs, "printer-supply")
	require.NotNil(t, sa)
	require.Len(t, sa.Values, 4)
	assert.Equal(t, goipp.TagString, sa.Values[0].T)
	first := string(sa.Values[0].V.(goipp.Binary))
	assert.Contains(t, first, "type=toner;")
	assert.Contains(t, first, "colorantname=black;")
	assert.Len(t, strs(t, attrs, "printer-supply-description"), 4)

	// Monochrome : un seul consommable.
	z := preset(t, "zebra-zd421-203")
	za := PrinterAttributes(info(z), nil)
	assert.Len(t, strs(t, za, "printer-supply"), 1)
	assert.Len(t, strs(t, za, "printer-supply-description"), 1)
}

// Les dates de changement correspondent au démarrage (printer-up-time = 1).
func TestChangeDateTimeIsServerStart(t *testing.T) {
	p := preset(t, "office-a4")
	in := info(p)
	in.Now = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	in.UpTime = 61
	attrs := PrinterAttributes(in, nil)
	v := find(attrs, "printer-config-change-date-time").Values[0].V.(goipp.Time)
	assert.True(t, v.Time.Equal(in.Now.Add(-60*time.Second)), v.Time)
}

// PWG 5100.14 : printer-icons (1setOf uri), servie par l'IHM.
func TestPrinterIconsAttribute(t *testing.T) {
	p := preset(t, "office-a4")
	in := info(p)
	in.IconURL = "http://h:8631/icons/printer-128.png"
	attrs := PrinterAttributes(in, nil)
	assert.Equal(t, []string{in.IconURL}, strs(t, attrs, "printer-icons"))
	assert.Equal(t, goipp.TagURI, find(attrs, "printer-icons").Values[0].T)
}

func TestGetPrinterAttributesIconURL(t *testing.T) {
	e := newEnv(t)
	m := newReq(goipp.OpGetPrinterAttributes, "ipp://localhost:631/ipp/print/bureau")
	m.Operation.Add(goipp.MakeAttribute("requested-attributes", goipp.TagKeyword, goipp.String("printer-icons")))
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Regexp(t, `^http://127\.0\.0\.1:8631/icons/printer-128\.png$`, opAttr(out.Printer, "printer-icons"))
}
