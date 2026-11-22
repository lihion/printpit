// Package detect identifie le langage d'impression d'un travail et compte
// les étiquettes ZPL.
package detect

import (
	"bytes"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/printpit/printpit/internal/printer"
)

const pjlUEL = "\x1b%-12345X"

var (
	pjlLanguage = regexp.MustCompile(`@PJL\s+ENTER\s+LANGUAGE\s*=\s*([A-Za-z0-9]+)`)
	zplTilde    = regexp.MustCompile(`^~[A-Z]{2}`)
	// Commande EPL : « N » seul, ou lettre de commande suivie de chiffres/virgules.
	eplLine = regexp.MustCompile(`^(N|[qQRrSsDdZzOoPpFf]\d+(,\d+)*|[AaBb]\d+,.*)$`)
	zplPQ   = regexp.MustCompile(`\^PQ(\d+)`)

	zplStatus     = regexp.MustCompile(`~H[SIQ][A-Z]{0,2}`)
	escposStatus  = regexp.MustCompile(`(?s)\x10\x04.|\x1d\x61.`)
	declaredTypes = map[string]printer.Language{
		"application/pdf":              printer.LangPDF,
		"application/postscript":       printer.LangPostScript,
		"application/vnd.hp-pcl":       printer.LangPCL,
		"image/pwg-raster":             printer.LangPWGRaster,
		"image/urf":                    printer.LangURF,
		"application/vnd.zebra-zpl":    printer.LangZPL,
		"application/vnd.zebra-epl":    printer.LangEPL,
		"application/vnd.epson.escpos": printer.LangESCPOS,
		"text/plain":                   printer.LangText,
	}
)

// Language détermine le langage : signature d'abord, puis format MIME
// déclaré, puis heuristique texte/binaire. head = 4 premiers Kio.
func Language(head []byte, declared string) printer.Language {
	if l, ok := bySignature(head); ok {
		return l
	}
	if mt, _, err := mime.ParseMediaType(declared); err == nil {
		if l, ok := declaredTypes[mt]; ok {
			return l
		}
	}
	if isText(head) {
		return printer.LangText
	}
	return printer.LangBinary
}

func bySignature(head []byte) (printer.Language, bool) {
	data := bytes.TrimLeft(head, " \t\r\n")
	// Préambule PJL : UEL puis lignes @PJL.
	if rest, ok := bytes.CutPrefix(data, []byte(pjlUEL)); ok {
		data = rest
	}
	if bytes.HasPrefix(data, []byte("@PJL")) {
		if m := pjlLanguage.FindSubmatch(data); m != nil {
			switch strings.ToUpper(string(m[1])) {
			case "PCL", "PCLXL":
				return printer.LangPCL, true
			case "POSTSCRIPT":
				return printer.LangPostScript, true
			}
		}
		// Sans ENTER LANGUAGE exploitable : examiner ce qui suit les lignes PJL.
		for bytes.HasPrefix(data, []byte("@PJL")) {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				return "", false
			}
			data = bytes.TrimLeft(data[i+1:], " \t\r\n")
		}
		data = bytes.TrimPrefix(data, []byte(pjlUEL))
		data = bytes.TrimLeft(data, " \t\r\n")
	}

	switch {
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return printer.LangPDF, true
	case bytes.HasPrefix(data, []byte("%!PS")):
		return printer.LangPostScript, true
	case bytes.HasPrefix(data, []byte("RaS2")):
		return printer.LangPWGRaster, true
	case bytes.HasPrefix(data, []byte("UNIRAST")):
		return printer.LangURF, true
	case bytes.HasPrefix(data, []byte("^XA")), zplTilde.Match(data):
		return printer.LangZPL, true
	case bytes.HasPrefix(data, []byte("\x1b@")):
		return printer.LangESCPOS, true
	case len(data) >= 2 && data[0] == 0x1b && bytes.IndexByte([]byte("E&*()%"), data[1]) >= 0:
		return printer.LangPCL, true
	}

	if isEPL(data) {
		return printer.LangEPL, true
	}
	// ESC/POS : commande d'initialisation ou de contrôle dans les premiers octets.
	early := data[:min(len(data), 64)]
	for _, sig := range []string{"\x1b@", "\x1d", "\x10\x04"} {
		if bytes.Contains(early, []byte(sig)) {
			return printer.LangESCPOS, true
		}
	}
	return "", false
}

// isEPL : la première ligne non vide est une commande EPL (conservateur).
func isEPL(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		return eplLine.MatchString(line)
	}
	return false
}

// isText : UTF-8 valide (une coupure finale au milieu d'un caractère est
// tolérée) et au moins 95 % de caractères imprimables ou blancs.
func isText(head []byte) bool {
	if len(head) == 0 {
		return true
	}
	if !utf8.Valid(head) {
		// Tolérer une séquence tronquée par la limite des 4 Kio.
		cut := len(head)
		for i := 1; i <= utf8.UTFMax && i <= len(head); i++ {
			if utf8.RuneStart(head[len(head)-i]) {
				cut = len(head) - i
				break
			}
		}
		if !utf8.Valid(head[:cut]) {
			return false
		}
		head = head[:cut]
	}
	total, ok := 0, 0
	for _, r := range string(head) {
		total++
		if unicode.IsPrint(r) || unicode.IsSpace(r) {
			ok++
		}
	}
	return total == 0 || ok*100 >= total*95
}

// ZPLLabels compte les étiquettes : somme, par bloc ^XA…^XZ, de max(1, n)
// où n est le premier paramètre numérique de ^PQ.
func ZPLLabels(data []byte) int {
	total := 0
	rest := data
	for {
		i := bytes.Index(rest, []byte("^XA"))
		if i < 0 {
			return total
		}
		rest = rest[i+3:]
		block := rest
		if j := bytes.Index(rest, []byte("^XZ")); j >= 0 {
			block, rest = rest[:j], rest[j+3:]
		} else {
			rest = nil
		}
		n := 1
		if m := zplPQ.FindSubmatch(block); m != nil {
			if v, err := strconv.Atoi(string(m[1])); err == nil && v > 1 {
				n = v
			}
		}
		total += n
	}
}

// OnlyStatusQueries indique s'il ne reste rien à imprimer une fois retirées
// les requêtes d'état (et les blancs). Les autres familles : faux, sauf
// données vides.
func OnlyStatusQueries(data []byte, kind printer.Kind) bool {
	switch kind {
	case printer.KindLabel:
		data = zplStatus.ReplaceAll(data, nil)
	case printer.KindReceipt:
		data = escposStatus.ReplaceAll(data, nil)
	}
	return len(bytes.TrimSpace(data)) == 0
}
