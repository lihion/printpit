package raw

import (
	"bytes"

	"github.com/printpit/printpit/internal/printer"
)

// tailMax borne le nombre d'octets gardés d'une lecture à l'autre.
const tailMax = 8

// statusResponder aiguille les requêtes d'état selon la famille d'imprimante.
type statusResponder struct{}

// NewStatusResponder retourne le répondeur d'état : ZPL pour les imprimantes
// d'étiquettes, ESC/POS pour les imprimantes de tickets, rien sinon.
func NewStatusResponder() StatusResponder { return statusResponder{} }

// Respond implémente StatusResponder.
func (statusResponder) Respond(p printer.Printer, st *ConnState, chunk []byte) []byte {
	var scan func(data []byte) (consumed int, resp []byte, partial int)
	switch p.Kind {
	case printer.KindLabel:
		scan = func(d []byte) (int, []byte, int) {
			return scanQueries(d, zplQueries, func(q []byte) []byte { return zplRespond(p, q) })
		}
	case printer.KindReceipt:
		scan = func(d []byte) (int, []byte, int) { return scanEscPos(d, p, st) }
	default:
		return nil
	}
	data := append(append([]byte{}, st.tail...), chunk...)
	_, resp, partial := scan(data)
	st.tail = nil
	if partial > 0 {
		st.tail = append([]byte{}, data[len(data)-partial:]...)
	}
	return resp
}

// partialQueryTail retourne la longueur du suffixe de data qui est le début
// (strict) d'une requête d'état de la famille, donc à compléter à la lecture suivante.
func partialQueryTail(kind printer.Kind, data []byte) int {
	var queries [][]byte
	switch kind {
	case printer.KindLabel:
		queries = zplQueries
	case printer.KindReceipt:
		queries = escposPrefixes
	default:
		return 0
	}
	for n := min(tailMax, len(data)); n > 0; n-- {
		suffix := data[len(data)-n:]
		for _, q := range queries {
			if len(q) > n && bytes.HasPrefix(q, suffix) {
				return n
			}
		}
	}
	return 0
}

// scanQueries cherche les requêtes complètes (littéraux) et concatène leurs réponses.
func scanQueries(data []byte, queries [][]byte, answer func(q []byte) []byte) (int, []byte, int) {
	var resp []byte
	i := 0
	for i < len(data) {
		matched := false
		for _, q := range queries {
			if bytes.HasPrefix(data[i:], q) {
				resp = append(resp, answer(q)...)
				i += len(q)
				matched = true
				break
			}
		}
		if !matched {
			i++
		}
	}
	return i, resp, partialQueryTail(printer.KindLabel, data)
}
