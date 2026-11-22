package raw

import "github.com/printpit/printpit/internal/printer"

// escposPrefixes : débuts de requêtes ESC/POS pouvant être coupés entre deux lectures.
var escposPrefixes = [][]byte{{0x10, 0x04, 0x00}, {0x1d, 0x61, 0x00}}

// scanEscPos cherche DLE EOT n et GS a n ; GS a active ou coupe l'ASB de la connexion.
func scanEscPos(data []byte, p printer.Printer, st *ConnState) (int, []byte, int) {
	var resp []byte
	doorOpen := faultIs(p, printer.FaultDoorOpen)
	mediaEmpty := faultIs(p, printer.FaultMediaEmpty)
	offline := faultIs(p, printer.FaultPaused) || doorOpen || mediaEmpty

	i := 0
	for i < len(data) {
		switch {
		case data[i] == 0x10 && i+2 < len(data) && data[i+1] == 0x04:
			n := data[i+2]
			i += 3
			b := byte(0x12)
			switch n {
			case 1:
				if offline {
					b |= 0x08
				}
			case 2:
				if doorOpen {
					b |= 0x04
				}
				if mediaEmpty {
					b |= 0x20
				}
				if doorOpen || mediaEmpty {
					b |= 0x40
				}
			case 3:
			case 4:
				if mediaEmpty {
					b |= 0x60
				}
			default:
				continue
			}
			resp = append(resp, b)
		case data[i] == 0x1d && i+2 < len(data) && data[i+1] == 0x61:
			n := data[i+2]
			i += 3
			st.asb = n != 0
			if st.asb {
				b0 := byte(0x10)
				if offline {
					b0 |= 0x08
				}
				if doorOpen {
					b0 |= 0x20
				}
				var b2 byte
				if mediaEmpty {
					b2 = 0x0C
				}
				resp = append(resp, b0, 0x00, b2, 0x00)
			}
		default:
			i++
		}
	}
	return i, resp, partialQueryTail(printer.KindReceipt, data)
}
