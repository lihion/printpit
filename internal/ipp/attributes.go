package ipp

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/OpenPrinting/goipp"
	"github.com/printpit/printpit/internal/printer"
)

// PrinterInfo regroupe le profil et l'état dynamique nécessaires aux attributs.
type PrinterInfo struct {
	Printer      printer.Printer
	URIs         []string // ipp puis ipps
	AdminURL     string
	IconURL      string   // printer-icons ; vide = attribut omis
	StateReasons []string // dérivés par le serveur de StateFromFault(Printer.Fault)
	State        int      // 3 inactive, 4 en cours, 5 arrêtée (idem)
	JobsQueued   int
	UpTime       int       // secondes
	OpTimeout    int       // multiple-operation-time-out (secondes) ; 0 = 600
	Now          time.Time // heure courante (printer-current-time) ; zéro = time.Now()
}

func kw(name string, vals ...string) goipp.Attribute { return strAttr(name, goipp.TagKeyword, vals) }

func strAttr(name string, tag goipp.Tag, vals []string) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, v := range vals {
		a.Values.Add(tag, goipp.String(v))
	}
	return a
}

func intsAttr(name string, tag goipp.Tag, vals ...int) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, v := range vals {
		a.Values.Add(tag, goipp.Integer(v))
	}
	return a
}

func colsAttr(name string, cols []goipp.Collection) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, c := range cols {
		a.Values.Add(goipp.TagBeginCollection, c)
	}
	return a
}

// Attributs composant le groupe job-template (valeurs par défaut et prises en charge).
var jobTemplateNames = map[string]bool{
	"copies-default": true, "copies-supported": true,
	"media-default": true, "media-ready": true, "media-supported": true,
	"media-col-default": true, "media-col-ready": true,
	"media-bottom-margin-supported": true, "media-left-margin-supported": true,
	"media-right-margin-supported": true, "media-top-margin-supported": true,
	"media-size-supported": true, "media-source-supported": true, "media-type-supported": true,
	"orientation-requested-default": true, "orientation-requested-supported": true,
	"output-bin-default": true, "output-bin-supported": true,
	"print-color-mode-default": true, "print-color-mode-supported": true,
	"print-quality-default": true, "print-quality-supported": true,
	"printer-resolution-default": true, "printer-resolution-supported": true,
	"sides-default": true, "sides-supported": true,
	"finishings-default": true, "finishings-supported": true, "page-ranges-supported": true,
	"print-content-optimize-default": true, "print-content-optimize-supported": true,
	"print-rendering-intent-default": true, "print-rendering-intent-supported": true,
	"multiple-document-handling-supported": true,
}

const mediaColDatabaseName = "media-col-database"

// PrinterAttributes retourne les attributs d'imprimante, triés par nom, filtrés
// par noms d'attributs ou groupes (all, printer-description, job-template).
// Une liste vide équivaut à « all ». Les noms inconnus sont ignorés.
func PrinterAttributes(info PrinterInfo, requested []string) goipp.Attributes {
	all := buildAttributes(info)
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	if len(requested) == 0 {
		return all
	}
	want := map[string]bool{}
	for _, r := range requested {
		want[r] = true
	}
	var out goipp.Attributes
	for _, a := range all {
		switch {
		case want["all"], want[a.Name]:
		case want["job-template"] && jobTemplateNames[a.Name]:
		case want["printer-description"] && a.Name != mediaColDatabaseName:
		default:
			continue
		}
		out = append(out, a)
	}
	return out
}

func buildAttributes(info PrinterInfo) goipp.Attributes {
	p := info.Printer
	state := info.State
	if state == 0 {
		state = StateIdle
	}
	reasons := info.StateReasons
	if len(reasons) == 0 {
		reasons = []string{"none"}
	}
	upTime := max(info.UpTime, 1)
	kind := p.Kind

	var attrs goipp.Attributes
	add := func(a goipp.Attribute) {
		if len(a.Values) > 0 { // un attribut sans valeur n'est pas encodable
			attrs = append(attrs, a)
		}
	}
	text := func(name, v string) { add(strAttr(name, goipp.TagText, []string{v})) }
	boolean := func(name string, v bool) {
		add(goipp.MakeAttr(name, goipp.TagBoolean, goipp.Boolean(v)))
	}

	// Jeu de caractères et langues.
	add(strAttr("charset-configured", goipp.TagCharset, []string{"utf-8"}))
	add(strAttr("charset-supported", goipp.TagCharset, []string{"utf-8"}))
	add(strAttr("natural-language-configured", goipp.TagLanguage, []string{"fr"}))
	add(strAttr("generated-natural-language-supported", goipp.TagLanguage, []string{"fr", "en"}))

	// Protocole.
	add(kw("compression-supported", "none", "gzip"))
	add(kw("ipp-features-supported", "ipp-everywhere"))
	add(kw("ipp-versions-supported", "1.1", "2.0"))
	boolean("multiple-document-jobs-supported", true)
	opTimeout := info.OpTimeout
	if opTimeout <= 0 {
		opTimeout = 600
	}
	add(intsAttr("multiple-operation-time-out", goipp.TagInteger, opTimeout))
	add(kw("multiple-operation-time-out-action", "abort-job"))
	add(kw("pdl-override-supported", "attempted"))
	var ops []int
	for _, op := range []goipp.Op{
		goipp.OpPrintJob, goipp.OpValidateJob, goipp.OpCreateJob, goipp.OpSendDocument,
		goipp.OpCancelJob, goipp.OpCloseJob, goipp.OpCancelMyJobs, goipp.OpGetJobAttributes, goipp.OpGetJobs,
		goipp.OpGetPrinterAttributes, goipp.OpIdentifyPrinter,
	} {
		ops = append(ops, int(op))
	}
	add(intsAttr("operations-supported", goipp.TagEnum, ops...))

	// Formats de document.
	add(strAttr("document-format-default", goipp.TagMimeType, []string{"application/octet-stream"}))
	add(strAttr("document-format-supported", goipp.TagMimeType, DocumentFormats(p)))

	// Gabarit de travail.
	add(intsAttr("copies-default", goipp.TagInteger, 1))
	add(intsAttr("finishings-default", goipp.TagEnum, finishingsNone))
	add(intsAttr("finishings-supported", goipp.TagEnum, finishingsNone))
	boolean("page-ranges-supported", true)
	add(kw("print-content-optimize-default", "auto"))
	add(kw("print-content-optimize-supported", "auto", "graphic", "photo", "text", "text-and-graphic"))
	add(kw("print-rendering-intent-default", "auto"))
	add(kw("print-rendering-intent-supported", "auto", "perceptual", "relative", "saturation"))
	add(kw("overrides-supported", "document-number", "pages"))
	boolean("preferred-attributes-supported", false)
	add(goipp.MakeAttr("copies-supported", goipp.TagRange, goipp.Range{Lower: 1, Upper: 999}))
	add(kw("identify-actions-default", "display"))
	add(kw("identify-actions-supported", "display", "sound"))
	add(kw("job-creation-attributes-supported",
		"copies", "document-format", "media", "media-col", "sides", "print-color-mode",
		"print-quality", "orientation-requested", "output-bin", "finishings", "page-ranges",
		"print-content-optimize", "print-rendering-intent", "overrides"))
	add(intsAttr("orientation-requested-default", goipp.TagEnum, 3))
	add(intsAttr("orientation-requested-supported", goipp.TagEnum, 3, 4, 5, 6))
	bin := "face-up"
	if kind == printer.KindDocument {
		bin = "face-down"
	}
	add(kw("output-bin-default", bin))
	add(kw("output-bin-supported", bin))
	colorModes, colorDefault := []string{"auto", "monochrome"}, "monochrome"
	docTypes := []string{"sgray_8"}
	if p.Color {
		colorModes, colorDefault = []string{"auto", "color", "monochrome"}, "auto"
		docTypes = append(docTypes, "srgb_8")
	}
	add(kw("print-color-mode-default", colorDefault))
	add(kw("print-color-mode-supported", colorModes...))
	add(kw("pwg-raster-document-type-supported", docTypes...))
	add(intsAttr("print-quality-default", goipp.TagEnum, 4))
	add(intsAttr("print-quality-supported", goipp.TagEnum, 3, 4, 5))
	sides := []string{"one-sided"}
	if p.Duplex {
		sides = append(sides, "two-sided-long-edge", "two-sided-short-edge")
	}
	add(kw("sides-default", "one-sided"))
	add(kw("sides-supported", sides...))

	// Résolutions.
	var res []goipp.Value
	for _, r := range p.Resolutions {
		res = append(res, goipp.Resolution{Xres: r, Yres: r, Units: goipp.UnitsDpi})
	}
	if len(res) > 0 {
		add(goipp.MakeAttr("printer-resolution-default", goipp.TagResolution, res[0]))
		add(goipp.MakeAttr("printer-resolution-supported", goipp.TagResolution, res[0], res[1:]...))
		add(goipp.MakeAttr("pwg-raster-document-resolution-supported", goipp.TagResolution, res[0], res[1:]...))
	}
	add(kw("pwg-raster-document-sheet-back", "normal"))
	add(kw("urf-supported", urfValues(p)...))

	// Supports.
	var dflt printer.Media
	for _, m := range p.Media {
		if m.Name == p.DefaultMedia {
			dflt = m
		}
	}
	if dflt.Name == "" && len(p.Media) > 0 {
		dflt = p.Media[0]
	}
	if dflt.Name != "" {
		add(kw("media-default", pwgName(dflt)))
		add(kw("media-ready", pwgName(dflt)))
		add(goipp.MakeAttr("media-col-default", goipp.TagBeginCollection, mediaColFor(kind, dflt, false)))
		add(goipp.MakeAttr("media-col-ready", goipp.TagBeginCollection, mediaColFor(kind, dflt, false)))
	}
	add(kw("media-supported", mediaSupportedNames(p)...))
	var sizes, database []goipp.Collection
	for _, m := range p.Media {
		sizes = append(sizes, mediaSize(m, true))
		database = append(database, mediaColFor(kind, m, true))
	}
	add(colsAttr("media-size-supported", sizes))
	add(colsAttr(mediaColDatabaseName, database))
	mg := marginHund(kind)
	for _, side := range []string{"bottom", "left", "right", "top"} {
		add(intsAttr("media-"+side+"-margin-supported", goipp.TagInteger, mg))
	}
	add(kw("media-source-supported", mediaSource(kind)))
	add(kw("media-col-supported", "media-size", "media-top-margin", "media-bottom-margin",
		"media-left-margin", "media-right-margin", "media-source", "media-type"))
	add(kw("media-type-supported", mediaType(kind)))

	// Description de l'imprimante.
	add(strAttr("printer-device-id", goipp.TagText, []string{deviceID(p)}))
	add(goipp.MakeAttr("printer-geo-location", goipp.TagUnknown, goipp.Void{}))
	text("printer-info", p.Name)
	boolean("printer-is-accepting-jobs", p.Fault == nil || p.Fault.Type != printer.FaultOffline)
	text("printer-location", p.Location)
	text("printer-make-and-model", strings.TrimSpace(p.Make+" "+p.Model))
	if info.AdminURL != "" {
		add(strAttr("printer-more-info", goipp.TagURI, []string{info.AdminURL}))
	}
	add(strAttr("printer-name", goipp.TagName, []string{p.Slug}))
	add(strAttr("printer-organization", goipp.TagText, []string{""}))
	add(strAttr("printer-organizational-unit", goipp.TagText, []string{""}))
	add(intsAttr("printer-state", goipp.TagEnum, state))
	add(kw("printer-state-reasons", reasons...))
	add(intsAttr("printer-up-time", goipp.TagInteger, upTime))
	add(strAttr("printer-uri-supported", goipp.TagURI, info.URIs))
	add(strAttr("printer-uuid", goipp.TagURI, []string{"urn:uuid:" + p.UUID}))
	// Pas de suivi d'horodatage : les changements de configuration et d'état
	// sont rapportés au démarrage du serveur (printer-up-time = 1).
	add(intsAttr("printer-config-change-time", goipp.TagInteger, 1))
	add(intsAttr("printer-state-change-time", goipp.TagInteger, 1))
	now := info.Now
	if now.IsZero() {
		now = time.Now()
	}
	add(goipp.MakeAttr("printer-current-time", goipp.TagDateTime, goipp.Time{Time: now}))
	// Instant du démarrage, cohérent avec les *-change-time valant 1.
	started := goipp.Time{Time: now.Add(-time.Duration(upTime-1) * time.Second)}
	add(goipp.MakeAttr("printer-config-change-date-time", goipp.TagDateTime, started))
	add(goipp.MakeAttr("printer-state-change-date-time", goipp.TagDateTime, started))
	add(kw("printer-get-attributes-supported", "document-format"))
	add(kw("which-jobs-supported", "completed", "not-completed"))
	boolean("job-ids-supported", true)
	add(kw("multiple-document-handling-supported", "separate-documents-uncollated-copies", "separate-documents-collated-copies"))
	ppm := 10
	if kind == printer.KindDocument {
		ppm = 20
	}
	add(intsAttr("pages-per-minute", goipp.TagInteger, ppm))
	if p.Color {
		add(intsAttr("pages-per-minute-color", goipp.TagInteger, ppm))
	}
	boolean("color-supported", p.Color)
	add(kw("pdf-versions-supported", "adobe-1.3", "adobe-1.4", "adobe-1.5", "adobe-1.6", "adobe-1.7", "iso-32000-1_2008"))
	if info.IconURL != "" {
		add(strAttr("printer-icons", goipp.TagURI, []string{info.IconURL}))
	}
	supplies, descriptions := supplyValues(p)
	supply := goipp.Attribute{Name: "printer-supply"}
	for _, v := range supplies {
		supply.Values.Add(goipp.TagString, goipp.Binary(v)) // octetString
	}
	add(supply)
	add(strAttr("printer-supply-description", goipp.TagText, descriptions))
	if info.AdminURL != "" {
		add(strAttr("printer-supply-info-uri", goipp.TagURI, []string{info.AdminURL}))
	}
	add(intsAttr("queued-job-count", goipp.TagInteger, info.JobsQueued))
	add(kw("uri-authentication-supported", slices.Repeat([]string{"none"}, len(info.URIs))...))
	var sec []string
	for _, u := range info.URIs {
		if strings.HasPrefix(u, "ipps:") {
			sec = append(sec, "tls")
		} else {
			sec = append(sec, "none")
		}
	}
	add(kw("uri-security-supported", sec...))
	return attrs
}

// finishingsNone : valeur « none » de l'énumération finishings.
const finishingsNone = 3

// supplyValues décrit les consommables (printer-supply, PWG 5100.13) : un
// toner noir, plus cyan, magenta et jaune pour une imprimante couleur. Les
// niveaux sont fixes : l'émulateur ne consomme rien.
func supplyValues(p printer.Printer) (supplies, descriptions []string) {
	type colorant struct{ name, label string }
	colorants := []colorant{{"black", "noir"}}
	if p.Color {
		colorants = append(colorants, colorant{"cyan", "cyan"}, colorant{"magenta", "magenta"}, colorant{"yellow", "jaune"})
	}
	kind, label := "toner", "Toner"
	if p.Kind != printer.KindDocument {
		kind, label = "other", "Consommable"
	}
	for i, c := range colorants {
		supplies = append(supplies, "index="+strconv.Itoa(i+1)+";class=supplyThatIsConsumed;type="+kind+
			";unit=percent;maxcapacity=100;level=80;colorantname="+c.name+";")
		descriptions = append(descriptions, label+" "+c.label)
	}
	return supplies, descriptions
}

var cmdNames = map[printer.Language]string{
	printer.LangPDF: "PDF", printer.LangPostScript: "POSTSCRIPT", printer.LangPCL: "PCL",
	printer.LangPWGRaster: "PWGRaster", printer.LangURF: "URF", printer.LangZPL: "ZPL",
	printer.LangEPL: "EPL", printer.LangESCPOS: "ESCPOS", printer.LangText: "TEXT",
}

var idCleaner = strings.NewReplacer(";", "", ":", "")

func deviceID(p printer.Printer) string {
	cmds := []string{"PDF", "PWGRaster", "URF"}
	for _, l := range p.Languages {
		if c, ok := cmdNames[l]; ok && !slices.Contains(cmds, c) {
			cmds = append(cmds, c)
		}
	}
	return "MFG:" + idCleaner.Replace(p.Make) + ";MDL:" + idCleaner.Replace(p.Model) + ";CMD:" + strings.Join(cmds, ",") + ";"
}
