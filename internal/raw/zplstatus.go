package raw

import (
	"fmt"
	"math"

	"github.com/printpit/printpit/internal/printer"
)

var zplQueries = [][]byte{[]byte("~HQES"), []byte("~HS"), []byte("~HI")}

// printerDPI retourne la première résolution déclarée (203 par défaut).
func printerDPI(p printer.Printer) int {
	if len(p.Resolutions) > 0 && p.Resolutions[0] > 0 {
		return p.Resolutions[0]
	}
	return 203
}

// faultIs indique si la panne simulée est du type donné.
func faultIs(p printer.Printer, t printer.FaultType) bool {
	return p.Fault != nil && p.Fault.Type == t
}

// zplRespond construit la réponse à une requête ZPL (~HS, ~HI, ~HQES).
func zplRespond(p printer.Printer, q []byte) []byte {
	const stx, etx = "\x02", "\x03\r\n"
	switch string(q) {
	case "~HS":
		dpi := printerDPI(p)
		lenDots := 0
		for _, m := range p.Media {
			if m.Name == p.DefaultMedia {
				lenDots = int(math.Round(m.HeightMM * float64(dpi) / 25.4))
			}
		}
		return []byte(fmt.Sprintf(
			stx+"030,%d,%d,%04d,000,0,0,0,000,0,0,0"+etx+
				stx+"000,0,%d,0,0,2,6,0,00000000,1,000"+etx+
				stx+"1234,0"+etx,
			b2i(faultIs(p, printer.FaultMediaEmpty)),
			b2i(faultIs(p, printer.FaultPaused)),
			lenDots,
			b2i(faultIs(p, printer.FaultDoorOpen)),
		))
	case "~HI":
		dpmm := int(math.Round(float64(printerDPI(p)) / 25.4))
		return []byte(fmt.Sprintf(stx+"%s,V84.20.18Z,%d,8192KB"+etx, p.Model, dpmm))
	case "~HQES":
		errHex := 0
		switch {
		case faultIs(p, printer.FaultMediaEmpty):
			errHex = 1
		case faultIs(p, printer.FaultDoorOpen):
			errHex = 4
		}
		return []byte(fmt.Sprintf(
			stx+"\r\n\r\n  PRINTER STATUS\r\n   ERRORS:         %d 00000000 %08X\r\n   WARNINGS:       0 00000000 00000000\r\n\x03\r\n",
			b2i(errHex != 0), errHex,
		))
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
