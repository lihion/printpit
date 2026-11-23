package ipp

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/OpenPrinting/goipp"
	"github.com/printpit/printpit/internal/printer"
)

const (
	rollMinLengthMM = 25.4
	rollMaxLengthMM = 3276.0
	docMarginHund   = 423 // marge des documents, en centièmes de mm
)

var pwgNameRe = regexp.MustCompile(`^[a-z0-9]+_[A-Za-z0-9.\-]+_[0-9.]+x[0-9.]+(mm|in)$`)

func fmtMM(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// hund convertit des millimètres en centièmes de millimètre (arrondi).
func hund(mm float64) int { return int(math.Round(mm * 100)) }

func isRoll(m printer.Media) bool { return m.HeightMM == 0 }

// pwgName donne le nom PWG self-describing d'un support (celui de l'imprimante
// s'il en a la forme, sinon un nom custom_ ou roll_max_ construit).
func pwgName(m printer.Media) string {
	if isRoll(m) {
		if strings.HasPrefix(m.Name, "roll_max_") || strings.HasPrefix(m.Name, "roll_min_") {
			return m.Name
		}
		mx, _ := rollNames(m)
		return mx
	}
	if pwgNameRe.MatchString(m.Name) {
		return m.Name
	}
	d := fmtMM(m.WidthMM) + "x" + fmtMM(m.HeightMM)
	return fmt.Sprintf("custom_%smm_%smm", d, d)
}

// rollNames retourne roll_max_ et roll_min_ d'un rouleau.
func rollNames(m printer.Media) (maxName, minName string) {
	w := fmtMM(m.WidthMM)
	return fmt.Sprintf("roll_max_%sx%smm", w, fmtMM(rollMaxLengthMM)),
		fmt.Sprintf("roll_min_%sx%smm", w, fmtMM(rollMinLengthMM))
}

// mediaSupportedNames liste les noms media-supported, sans doublon.
func mediaSupportedNames(p printer.Printer) []string {
	var names []string
	add := func(n string) {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, m := range p.Media {
		if isRoll(m) {
			mx, mn := rollNames(m)
			add(pwgName(m))
			add(mx)
			add(mn)
			continue
		}
		add(pwgName(m))
	}
	return names
}

// inferKind déduit la famille d'un support seul (utilisé par MediaCol).
func inferKind(m printer.Media) printer.Kind {
	switch {
	case isRoll(m):
		return printer.KindReceipt
	case strings.Contains(m.Name, "label"), strings.HasPrefix(m.Name, "om_"), strings.HasPrefix(m.Name, "oe_"):
		return printer.KindLabel
	default:
		return printer.KindDocument
	}
}

// mediaSource : « main-roll » pour les tickets, « main » sinon (documents et étiquettes).
func mediaSource(k printer.Kind) string {
	if k == printer.KindReceipt {
		return "main-roll"
	}
	return "main"
}

func mediaType(k printer.Kind) string {
	switch k {
	case printer.KindLabel:
		return "labels"
	case printer.KindReceipt:
		return "continuous"
	default:
		return "stationery"
	}
}

func marginHund(k printer.Kind) int {
	if k == printer.KindDocument {
		return docMarginHund
	}
	return 0
}

func intAttr(name string, v int) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagInteger, goipp.Integer(v))
}

// mediaSize construit la collection media-size ; rangeY remplace la longueur d'un rouleau par une plage.
func mediaSize(m printer.Media, rangeY bool) goipp.Collection {
	var y goipp.Attribute
	switch {
	case isRoll(m) && rangeY:
		y = goipp.MakeAttr("y-dimension", goipp.TagRange, goipp.Range{Lower: hund(rollMinLengthMM), Upper: hund(rollMaxLengthMM)})
	case isRoll(m):
		y = intAttr("y-dimension", hund(rollMaxLengthMM))
	default:
		y = intAttr("y-dimension", hund(m.HeightMM))
	}
	return goipp.Collection{intAttr("x-dimension", hund(m.WidthMM)), y}
}

func mediaColFor(k printer.Kind, m printer.Media, rangeY bool) goipp.Collection {
	mg := marginHund(k)
	return goipp.Collection{
		goipp.MakeAttr("media-size", goipp.TagBeginCollection, mediaSize(m, rangeY)),
		intAttr("media-bottom-margin", mg),
		intAttr("media-left-margin", mg),
		intAttr("media-right-margin", mg),
		intAttr("media-top-margin", mg),
		goipp.MakeAttr("media-source", goipp.TagKeyword, goipp.String(mediaSource(k))),
		goipp.MakeAttr("media-type", goipp.TagKeyword, goipp.String(mediaType(k))),
	}
}

// MediaCol construit la collection media-col d'un support (dimensions en
// centièmes de mm). La famille est déduite du support : rouleau = ticket
// (longueur maximale), nom d'étiquette = marges 0, sinon document (marges 423).
func MediaCol(m printer.Media) goipp.Collection {
	return mediaColFor(inferKind(m), m, false)
}

// URFString retourne la chaîne URF (urf-supported) de l'imprimante.
func URFString(p printer.Printer) string {
	return strings.Join(urfValues(p), ",")
}

func urfValues(p printer.Printer) []string {
	v := []string{"V1.4", "W8"}
	if p.Color {
		v = append(v, "SRGB24")
	}
	v = append(v, "CP1")
	if p.Kind == printer.KindDocument {
		v = append(v, "IS1", "MT1")
	}
	// RS est une liste de résolutions séparées par « - » (triées, sans doublon).
	res := slices.Clone(p.Resolutions)
	slices.Sort(res)
	res = slices.Compact(res)
	if len(res) > 0 {
		parts := make([]string, len(res))
		for i, r := range res {
			parts[i] = strconv.Itoa(r)
		}
		v = append(v, "RS"+strings.Join(parts, "-"))
	}
	if p.Duplex {
		v = append(v, "DM1")
	}
	return v
}

// DocumentFormats liste les types MIME acceptés par l'imprimante.
func DocumentFormats(p printer.Printer) []string {
	// Socle IPP Everywhere (PWG 5100.14 : JPEG, PWG Raster et PDF) et AirPrint (URF).
	f := []string{"application/pdf", "image/jpeg", "image/pwg-raster", "image/urf", "application/octet-stream"}
	extra := map[printer.Language]string{
		printer.LangPostScript: "application/postscript",
		printer.LangPCL:        "application/vnd.hp-pcl",
		printer.LangZPL:        "application/vnd.zebra-zpl",
		printer.LangEPL:        "application/vnd.zebra-epl",
		printer.LangESCPOS:     "application/vnd.epson.escpos",
		printer.LangText:       "text/plain",
	}
	for _, l := range p.Languages {
		if mt, ok := extra[l]; ok && !slices.Contains(f, mt) {
			f = append(f, mt)
		}
	}
	return f
}
