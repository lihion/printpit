package ipp

import (
	"net/http"
	"testing"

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
