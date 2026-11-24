// Package mdns annonce les imprimantes virtuelles par mDNS / DNS-SD.
package mdns

import (
	"strings"

	"github.com/printpit/printpit/internal/ipp"
	"github.com/printpit/printpit/internal/printer"
)

// IPPTXT construit les enregistrements TXT d'une imprimante IPP ; tls ajoute
// TLS=1.2 (annonce _ipps). L'ordre est stable.
func IPPTXT(p printer.Printer, adminURL string, tls bool) []string {
	paperMax := "<legal-A4"
	if p.Kind == printer.KindDocument {
		paperMax = "legal-A4"
	}
	kind := string(p.Kind)
	txt := []string{
		"txtvers=1",
		"qtotal=1",
		"rp=ipp/print/" + p.Slug,
		"ty=" + p.Make + " " + p.Model,
		"product=(" + p.Model + ")",
		"note=" + p.Location,
		"adminurl=" + adminURL + "/#/printers",
		"pdl=" + strings.Join(ipp.DocumentFormats(p), ","),
		"UUID=" + p.UUID,
		"Color=" + tf(p.Color),
		"Duplex=" + tf(p.Duplex),
		"URF=" + ipp.URFString(p),
		"kind=" + kind,
		"PaperMax=" + paperMax,
	}
	if tls {
		txt = append(txt, "TLS=1.2")
	}
	return append(txt, "mopria-certified=2.0", "priority=0")
}

func tf(b bool) string {
	if b {
		return "T"
	}
	return "F"
}
