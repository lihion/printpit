package mdns

import (
	"testing"

	"github.com/printpit/printpit/internal/ipp"
	"github.com/printpit/printpit/internal/printer"
	"github.com/stretchr/testify/require"
)

func officeA4() printer.Printer {
	p := printer.Presets()[0].Printer
	p.Slug = "office-a4"
	p.UUID = "11111111-2222-3333-4444-555555555555"
	p.Location = "Salle 2"
	return p
}

func TestIPPTXTOfficeA4(t *testing.T) {
	p := officeA4()
	got := IPPTXT(p, "http://hote:8631", false)
	want := []string{
		"txtvers=1",
		"qtotal=1",
		"rp=ipp/print/office-a4",
		"ty=HP LaserJet Pro M479fdw",
		"product=(LaserJet Pro M479fdw)",
		"note=Salle 2",
		"adminurl=http://hote:8631/#/printers",
		"pdl=application/pdf,image/jpeg,image/pwg-raster,image/urf,application/octet-stream,application/postscript,application/vnd.hp-pcl,text/plain",
		"UUID=11111111-2222-3333-4444-555555555555",
		"Color=T",
		"Duplex=T",
		"URF=" + ipp.URFString(p),
		"kind=document",
		"PaperMax=legal-A4",
		"mopria-certified=2.0",
		"priority=0",
	}
	require.Equal(t, want, got)
	require.Contains(t, IPPTXT(p, "x", true), "TLS=1.2")
	require.NotContains(t, got, "TLS=1.2")
}

func TestIPPTXTReceiptAndLabel(t *testing.T) {
	p := officeA4()
	p.Kind = printer.KindReceipt
	p.Color, p.Duplex = false, false
	txt := IPPTXT(p, "x", false)
	require.Contains(t, txt, "kind=receipt")
	require.Contains(t, txt, "PaperMax=<legal-A4")
	require.Contains(t, txt, "Color=F")
	p.Kind = printer.KindLabel
	require.Contains(t, IPPTXT(p, "x", false), "kind=label")
}
