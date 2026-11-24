// Package pdfinfo compte les pages d'un PDF en Go pur, sans rasteriseur.
//
// Le compte suit la structure du document (xref, /Root, /Pages, /Count) et se
// replie sur un comptage textuel des objets /Type /Page quand cette structure
// est inutilisable (xref cassée, fichier tronqué). Toutes les lectures et
// décompressions sont bornées : l'entrée est considérée comme hostile.
package pdfinfo

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	smallWindow   = 64 << 10  // première fenêtre d'objet, agrandie seulement si nécessaire
	maxRowLen     = 1 << 20   // largeur de ligne maximale du prédicteur PNG
	tailSize      = 64 << 10  // fin de fichier lue pour startxref
	objWindow     = 1 << 20   // fenêtre de lecture d'un objet indirect
	maxInflate    = 16 << 20  // plafond de décompression d'un flux
	maxInflateAll = 256 << 20 // plafond cumulé de décompression
	maxObjects    = 10000     // objets chargés ou flux d'objets parcourus
	maxDepth      = 64        // profondeur d'imbrication et de l'arbre de pages
	maxSections   = 256       // longueur de la chaîne /Prev
	maxEntries    = 5 << 20   // entrées xref retenues
	maxPages      = 1 << 24   // /Count au-delà est jugé mensonger
	scanChunk     = 4 << 20
	scanOverlap   = 64
)

var (
	errStructure = errors.New("structure PDF inexploitable")
	errLimit     = errors.New("limite de parcours PDF dépassée")
)

// PageCount renvoie le nombre de pages du PDF lu par r (size octets).
// Rien trouvé : 0 et une erreur.
func PageCount(r io.ReaderAt, size int64) (int, error) {
	if size <= 0 {
		return 0, errors.New("PDF vide")
	}
	n, encrypted, err := countStructured(r, size)
	if err == nil && n > 0 {
		return n, nil
	}
	n, err = countFallback(r, size, !encrypted)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, errors.New("aucune page PDF trouvée")
	}
	return n, nil
}

// --- Modèle d'objets PDF ---

type name string

type ref struct{ num, gen int }

type dict map[string]any

// entry décrit un objet dans la xref : kind 0 libre, 1 offset (a), 2 dans le
// flux d'objets a à l'index b.
type entry struct {
	kind uint8
	a, b int64
}

type objStm struct {
	data  []byte
	first int
	nums  []int
	offs  []int
}

type doc struct {
	r        io.ReaderAt
	size     int64
	xref     map[int]entry
	trailer  dict
	loaded   int
	inflated int64
	objStms  map[int]*objStm
}

// countStructured suit xref, /Root, /Pages et /Count. Le booléen indique un
// PDF chiffré (le repli ne doit alors lire que le texte brut).
func countStructured(r io.ReaderAt, size int64) (int, bool, error) {
	d := &doc{r: r, size: size, xref: map[int]entry{}, objStms: map[int]*objStm{}}
	if err := d.readXrefChain(); err != nil {
		return 0, false, err
	}
	if _, ok := d.trailer["Encrypt"]; ok {
		return 0, true, errors.New("PDF chiffré")
	}
	root, err := d.resolveDict(d.trailer["Root"])
	if err != nil {
		return 0, false, fmt.Errorf("/Root : %w", err)
	}
	pages, err := d.resolveDict(root["Pages"])
	if err != nil {
		return 0, false, fmt.Errorf("/Pages : %w", err)
	}
	if c, err := d.resolve(pages["Count"]); err == nil {
		if n, ok := c.(int); ok && n > 0 && n <= maxPages {
			return n, false, nil
		}
	}
	// Pas de /Count exploitable : parcours borné de l'arbre.
	n, err := d.walk(pages, 0, map[int]bool{pagesRefNum(root["Pages"]): true})
	if err != nil {
		return 0, false, err
	}
	return n, false, nil
}

func pagesRefNum(v any) int {
	if rf, ok := v.(ref); ok {
		return rf.num
	}
	return -1
}

// walk compte les feuilles de l'arbre de pages ; les cycles et les arbres trop
// profonds sont des erreurs.
func (d *doc) walk(node dict, depth int, visiting map[int]bool) (int, error) {
	if depth > maxDepth {
		return 0, errLimit
	}
	kids, ok := node["Kids"]
	if !ok {
		return 1, nil
	}
	arr, err := d.resolve(kids)
	if err != nil {
		return 0, err
	}
	list, ok := arr.([]any)
	if !ok {
		return 0, errStructure
	}
	total := 0
	for _, k := range list {
		rf, ok := k.(ref)
		if !ok {
			return 0, errStructure
		}
		if visiting[rf.num] {
			return 0, errors.New("cycle dans l'arbre de pages")
		}
		child, err := d.resolveDict(k)
		if err != nil {
			return 0, err
		}
		visiting[rf.num] = true
		n, err := d.walk(child, depth+1, visiting)
		delete(visiting, rf.num)
		if err != nil {
			return 0, err
		}
		total += n
		if total > maxPages {
			return 0, errLimit
		}
	}
	return total, nil
}

// --- Xref ---

func (d *doc) readXrefChain() error {
	tailLen := min(d.size, int64(tailSize))
	tail := make([]byte, tailLen)
	if _, err := d.r.ReadAt(tail, d.size-tailLen); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	i := bytes.LastIndex(tail, []byte("startxref"))
	if i < 0 {
		return errors.New("startxref absent")
	}
	p := &parser{b: tail, pos: i + len("startxref")}
	v, err := p.value(0)
	if err != nil {
		return err
	}
	off, ok := v.(int)
	if !ok || off <= 0 || int64(off) >= d.size {
		return errors.New("startxref invalide")
	}

	seen := map[int64]bool{}
	next := int64(off)
	for n := 0; ; n++ {
		if n >= maxSections || seen[next] {
			return errors.New("chaîne xref trop longue ou cyclique")
		}
		seen[next] = true
		tr, err := d.readSection(next)
		if err != nil {
			return err
		}
		if d.trailer == nil {
			d.trailer = tr
		}
		prev, ok := tr["Prev"].(int)
		if !ok {
			break
		}
		if prev <= 0 || int64(prev) >= d.size {
			return errors.New("/Prev invalide")
		}
		next = int64(prev)
	}
	if _, ok := d.trailer["Root"]; !ok {
		return errors.New("/Root absent")
	}
	return nil
}

// readSection lit une section xref (table ou flux) et renvoie son trailer.
func (d *doc) readSection(off int64) (dict, error) {
	win, err := d.window(off, smallWindow)
	if err != nil {
		return nil, err
	}
	p := &parser{b: win}
	p.skipSpace()
	if bytes.HasPrefix(win[p.pos:], []byte("xref")) {
		tr, err := d.readTable(off + int64(p.pos) + 4)
		if err != nil {
			return nil, err
		}
		// Fichier hybride : le flux référencé complète la table (priorité moindre).
		if x, ok := tr["XRefStm"].(int); ok && x > 0 && int64(x) < d.size {
			if _, err := d.readXrefStream(int64(x)); err != nil {
				return nil, err
			}
		}
		return tr, nil
	}
	return d.readXrefStream(off)
}

func (d *doc) add(num int, e entry) error {
	if _, ok := d.xref[num]; ok {
		return nil // la révision la plus récente est lue en premier
	}
	if len(d.xref) >= maxEntries {
		return errLimit
	}
	d.xref[num] = e
	return nil
}

func (d *doc) readTable(off int64) (dict, error) {
	br := bufio.NewReaderSize(io.NewSectionReader(d.r, off, d.size-off), 64<<10)
	for {
		w, err := readWord(br)
		if err != nil {
			return nil, err
		}
		if w == "trailer" {
			break
		}
		start, err1 := strconv.Atoi(w)
		cw, err := readWord(br)
		if err != nil {
			return nil, err
		}
		cnt, err2 := strconv.Atoi(cw)
		if err1 != nil || err2 != nil || start < 0 || cnt < 0 {
			return nil, errors.New("sous-section xref invalide")
		}
		for i := range cnt {
			offW, err := readWord(br)
			if err != nil {
				return nil, err
			}
			if _, err = readWord(br); err != nil {
				return nil, err
			}
			kind, err := readWord(br)
			if err != nil {
				return nil, err
			}
			o, perr := strconv.ParseInt(offW, 10, 64)
			if perr != nil || (kind != "n" && kind != "f") {
				return nil, errors.New("entrée xref invalide")
			}
			e := entry{}
			if kind == "n" {
				e = entry{kind: 1, a: o}
			}
			if err := d.add(start+i, e); err != nil {
				return nil, err
			}
		}
	}
	rest, err := io.ReadAll(io.LimitReader(br, objWindow))
	if err != nil {
		return nil, err
	}
	v, err := (&parser{b: rest}).value(0)
	if err != nil {
		return nil, err
	}
	tr, ok := v.(dict)
	if !ok {
		return nil, errors.New("trailer invalide")
	}
	return tr, nil
}

// readWord lit le prochain mot séparé par des blancs.
func readWord(br *bufio.Reader) (string, error) {
	var sb []byte
	for {
		c, err := br.ReadByte()
		if err != nil {
			if len(sb) > 0 && errors.Is(err, io.EOF) {
				return string(sb), nil
			}
			return "", err
		}
		if isSpace(c) {
			if len(sb) > 0 {
				return string(sb), nil
			}
			continue
		}
		if len(sb) > 32 {
			return "", errors.New("mot xref trop long")
		}
		sb = append(sb, c)
	}
}

func (d *doc) readXrefStream(off int64) (dict, error) {
	o, err := d.parseAt(off)
	if err != nil {
		return nil, err
	}
	dc, ok := o.value.(dict)
	if !ok || o.stream < 0 {
		return nil, errors.New("flux xref invalide")
	}
	if t, _ := dc["Type"].(name); t != "XRef" {
		return nil, errors.New("flux xref : /Type /XRef attendu")
	}
	data, err := d.decodeStream(dc, o.stream)
	if err != nil {
		return nil, err
	}
	w, ok := dc["W"].([]any)
	if !ok || len(w) != 3 {
		return nil, errors.New("/W invalide")
	}
	var wd [3]int
	rowLen := 0
	for i, v := range w {
		n, ok := v.(int)
		if !ok || n < 0 || n > 8 {
			return nil, errors.New("/W invalide")
		}
		wd[i] = n
		rowLen += n
	}
	if rowLen == 0 {
		return nil, errors.New("/W nul")
	}
	size, _ := dc["Size"].(int)
	index := []int{0, size}
	if ix, ok := dc["Index"].([]any); ok {
		index = index[:0]
		for _, v := range ix {
			n, ok := v.(int)
			if !ok {
				return nil, errors.New("/Index invalide")
			}
			index = append(index, n)
		}
		if len(index)%2 != 0 {
			return nil, errors.New("/Index invalide")
		}
	}
	pos := 0
	for s := 0; s+1 < len(index); s += 2 {
		for i := range index[s+1] {
			if pos+rowLen > len(data) {
				return nil, errors.New("flux xref tronqué")
			}
			row := data[pos : pos+rowLen]
			pos += rowLen
			f := [3]int64{1, 0, 0}
			at := 0
			for k := range 3 {
				if wd[k] == 0 {
					at += wd[k]
					continue
				}
				var v int64
				for _, c := range row[at : at+wd[k]] {
					v = v<<8 | int64(c)
				}
				f[k] = v
				at += wd[k]
			}
			var e entry
			switch f[0] {
			case 1:
				e = entry{kind: 1, a: f[1]}
			case 2:
				e = entry{kind: 2, a: f[1], b: f[2]}
			}
			if err := d.add(index[s]+i, e); err != nil {
				return nil, err
			}
		}
	}
	return dc, nil
}

// --- Chargement d'objets ---

type parsedObj struct {
	num    int
	value  any
	stream int64 // offset du flux dans le fichier, -1 si absent
}

func (d *doc) window(off int64, max int64) ([]byte, error) {
	if off < 0 || off >= d.size {
		return nil, errors.New("offset hors fichier")
	}
	n := min(d.size-off, max)
	buf := make([]byte, n)
	if _, err := d.r.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf, nil
}

// parseAt lit « n g obj … » à l'offset donné.
func (d *doc) parseAt(off int64) (parsedObj, error) {
	d.loaded++
	if d.loaded > maxObjects {
		return parsedObj{}, errLimit
	}
	o, err := d.parseWindow(off, smallWindow)
	if errors.Is(err, io.ErrUnexpectedEOF) && d.size-off > smallWindow {
		o, err = d.parseWindow(off, objWindow) // gros dictionnaire : fenêtre élargie
	}
	return o, err
}

func (d *doc) parseWindow(off, size int64) (parsedObj, error) {
	win, err := d.window(off, size)
	if err != nil {
		return parsedObj{}, err
	}
	p := &parser{b: win}
	nv, err := p.value(0)
	if err != nil {
		return parsedObj{}, err
	}
	if _, err := p.value(0); err != nil {
		return parsedObj{}, err
	}
	kw, err := p.keyword()
	if err != nil || kw != "obj" {
		return parsedObj{}, errors.New("« obj » attendu")
	}
	num, ok := nv.(int)
	if !ok {
		return parsedObj{}, errors.New("numéro d'objet invalide")
	}
	v, err := p.value(0)
	if err != nil {
		return parsedObj{}, err
	}
	out := parsedObj{num: num, value: v, stream: -1}
	p.skipSpace()
	if bytes.HasPrefix(win[p.pos:], []byte("stream")) {
		q := p.pos + len("stream")
		if q < len(win) && win[q] == '\r' {
			q++
		}
		if q < len(win) && win[q] == '\n' {
			q++
		}
		out.stream = off + int64(q)
	}
	return out, nil
}

// object charge l'objet num (direct ou dans un flux d'objets).
func (d *doc) object(num int) (any, error) {
	e, ok := d.xref[num]
	if !ok || e.kind == 0 {
		return nil, fmt.Errorf("objet %d absent de la xref", num)
	}
	if e.kind == 1 {
		o, err := d.parseAt(e.a)
		if err != nil {
			return nil, err
		}
		if o.num != num {
			return nil, fmt.Errorf("objet %d : en-tête de l'objet %d", num, o.num)
		}
		return o.value, nil
	}
	d.loaded++
	if d.loaded > maxObjects {
		return nil, errLimit
	}
	stm, err := d.loadObjStm(int(e.a))
	if err != nil {
		return nil, err
	}
	idx := -1
	for i, n := range stm.nums {
		if n == num {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("objet %d absent du flux %d", num, e.a)
	}
	start := stm.first + stm.offs[idx]
	if start < 0 || start >= len(stm.data) {
		return nil, errors.New("offset d'objet compressé invalide")
	}
	return (&parser{b: stm.data, pos: start}).value(0)
}

func (d *doc) loadObjStm(num int) (*objStm, error) {
	if s, ok := d.objStms[num]; ok {
		return s, nil
	}
	e, ok := d.xref[num]
	if !ok || e.kind != 1 {
		return nil, errors.New("flux d'objets introuvable")
	}
	o, err := d.parseAt(e.a)
	if err != nil {
		return nil, err
	}
	dc, ok := o.value.(dict)
	if !ok || o.stream < 0 || o.num != num {
		return nil, errors.New("flux d'objets invalide")
	}
	n, _ := dc["N"].(int)
	first, _ := dc["First"].(int)
	if n < 0 || n > maxEntries || first < 0 {
		return nil, errors.New("flux d'objets invalide")
	}
	data, err := d.decodeStream(dc, o.stream)
	if err != nil {
		return nil, err
	}
	if first > len(data) {
		return nil, errors.New("/First hors du flux")
	}
	s := &objStm{data: data, first: first}
	p := &parser{b: data[:first]}
	for range n {
		a, err1 := p.value(0)
		b, err2 := p.value(0)
		an, ok1 := a.(int)
		bn, ok2 := b.(int)
		if err1 != nil || err2 != nil || !ok1 || !ok2 {
			return nil, errors.New("en-tête de flux d'objets invalide")
		}
		s.nums = append(s.nums, an)
		s.offs = append(s.offs, bn)
	}
	d.objStms[num] = s
	return s, nil
}

func (d *doc) resolve(v any) (any, error) {
	for range 8 {
		rf, ok := v.(ref)
		if !ok {
			return v, nil
		}
		var err error
		if v, err = d.object(rf.num); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("chaîne de références trop longue")
}

func (d *doc) resolveDict(v any) (dict, error) {
	r, err := d.resolve(v)
	if err != nil {
		return nil, err
	}
	dc, ok := r.(dict)
	if !ok {
		return nil, errStructure
	}
	return dc, nil
}

// --- Flux ---

// decodeStream décompresse le flux commençant à off (Flate seulement, avec
// prédicteur PNG éventuel).
func (d *doc) decodeStream(dc dict, off int64) ([]byte, error) {
	if !flateOnly(dc["Filter"]) {
		return nil, errors.New("filtre de flux non pris en charge")
	}
	data, err := d.inflate(off)
	if err != nil {
		return nil, err
	}
	parms := dc["DecodeParms"]
	if arr, ok := parms.([]any); ok && len(arr) == 1 {
		parms = arr[0]
	}
	pd, _ := parms.(dict)
	if pd == nil {
		return data, nil
	}
	pred, _ := pd["Predictor"].(int)
	switch {
	case pred <= 1:
		return data, nil
	case pred >= 10:
		cols, colors, bpc := intOr(pd["Columns"], 1), intOr(pd["Colors"], 1), intOr(pd["BitsPerComponent"], 8)
		return pngUnpredict(data, cols, colors, bpc)
	}
	return nil, errors.New("prédicteur non pris en charge")
}

func intOr(v any, def int) int {
	if n, ok := v.(int); ok {
		return n
	}
	return def
}

func flateOnly(f any) bool {
	if arr, ok := f.([]any); ok && len(arr) == 1 {
		f = arr[0]
	}
	n, ok := f.(name)
	return ok && (n == "FlateDecode" || n == "Fl")
}

func (d *doc) inflate(off int64) ([]byte, error) {
	data, err := inflateAt(d.r, off, d.size)
	d.inflated += int64(len(data))
	if d.inflated > maxInflateAll {
		return nil, errLimit
	}
	return data, err
}

// inflateAt décompresse un flux zlib commençant à off, plafonné à maxInflate.
// En cas de flux tronqué, les octets déjà décodés sont renvoyés avec l'erreur.
func inflateAt(r io.ReaderAt, off, size int64) ([]byte, error) {
	if off < 0 || off >= size {
		return nil, errors.New("flux hors fichier")
	}
	zr, err := zlib.NewReader(bufio.NewReader(io.NewSectionReader(r, off, size-off)))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	data, err := io.ReadAll(io.LimitReader(zr, maxInflate+1))
	if len(data) > maxInflate {
		return nil, errors.New("flux trop volumineux après décompression")
	}
	return data, err
}

func pngUnpredict(data []byte, cols, colors, bpc int) ([]byte, error) {
	if cols <= 0 || (cols*colors*bpc+7)/8 > maxRowLen || colors <= 0 || bpc <= 0 || cols > 1<<20 || colors > 32 || bpc > 16 {
		return nil, errors.New("paramètres de prédicteur invalides")
	}
	bpp := max(1, colors*bpc/8)
	rowLen := (cols*colors*bpc + 7) / 8
	out := make([]byte, 0, len(data))
	prev := make([]byte, rowLen)
	for i := 0; i+1+rowLen <= len(data); i += 1 + rowLen {
		tag := data[i]
		row := append([]byte(nil), data[i+1:i+1+rowLen]...)
		for j := range row {
			var a, c byte
			if j >= bpp {
				a = row[j-bpp]
				c = prev[j-bpp]
			}
			b := prev[j]
			switch tag {
			case 0:
			case 1:
				row[j] += a
			case 2:
				row[j] += b
			case 3:
				row[j] += byte((int(a) + int(b)) / 2)
			case 4:
				row[j] += paeth(a, b, c)
			default:
				return nil, errors.New("tag de prédicteur PNG invalide")
			}
		}
		out = append(out, row...)
		prev = row
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	}
	return c
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// --- Repli textuel ---

// countFallback compte les « /Type /Page » dans le texte brut et, si
// withStreams, dans les flux d'objets (/Type /ObjStm) décompressés.
func countFallback(r io.ReaderAt, size int64, withStreams bool) (int, error) {
	total := 0
	var objStms []int64
	var carry []byte
	buf := make([]byte, scanChunk)
	var pos int64
	for pos < size {
		n, err := r.ReadAt(buf[:min(int64(scanChunk), size-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if n == 0 {
			break
		}
		data := append(carry, buf[:n]...)
		base := pos - int64(len(carry))
		final := pos+int64(n) >= size
		limit := len(data)
		if !final {
			limit = max(0, len(data)-scanOverlap)
		}
		pages, stms := scanTypes(data, limit)
		total += pages
		for _, s := range stms {
			objStms = append(objStms, base+int64(s))
		}
		if !final {
			carry = append([]byte(nil), data[limit:]...)
		}
		pos += int64(n)
	}
	if !withStreams {
		return total, nil
	}
	inflated := int64(0)
	for i, at := range objStms {
		if i >= maxObjects || inflated > maxInflateAll {
			break
		}
		start, ok := streamStart(r, at, size)
		if !ok {
			continue
		}
		data, _ := inflateAt(r, start, size) // données partielles acceptées
		inflated += int64(len(data))
		pages, _ := scanTypes(data, len(data))
		total += pages
	}
	return total, nil
}

// streamStart trouve le début des données du flux qui suit la position at.
func streamStart(r io.ReaderAt, at, size int64) (int64, bool) {
	n := min(size-at, int64(smallWindow))
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, at); err != nil && !errors.Is(err, io.EOF) {
		return 0, false
	}
	i := bytes.Index(buf, []byte("stream"))
	for i >= 0 {
		q := i + len("stream")
		if i > 0 && buf[i-1] == 'd' { // « endstream » d'un objet précédent
			j := bytes.Index(buf[q:], []byte("stream"))
			if j < 0 {
				return 0, false
			}
			i = q + j
			continue
		}
		if q < len(buf) && buf[q] == '\r' {
			q++
		}
		if q < len(buf) && buf[q] == '\n' {
			q++
		}
		return at + int64(q), true
	}
	return 0, false
}

// scanTypes compte les « /Type /Page » débutant avant limit et relève les
// positions des « /Type /ObjStm ».
func scanTypes(data []byte, limit int) (pages int, objStms []int) {
	for from := 0; from < limit; {
		i := bytes.Index(data[from:limit], []byte("/Type"))
		if i < 0 {
			break
		}
		at := from + i
		from = at + len("/Type")
		j := from
		for j < len(data) && j < from+16 && isSpace(data[j]) {
			j++
		}
		switch {
		case hasName(data, j, "/Page"):
			pages++
		case hasName(data, j, "/ObjStm"):
			objStms = append(objStms, at)
		}
	}
	return pages, objStms
}

// hasName vérifie que data contient exactement le nom lit à la position j.
func hasName(data []byte, j int, lit string) bool {
	if !bytes.HasPrefix(data[j:], []byte(lit)) {
		return false
	}
	k := j + len(lit)
	return k >= len(data) || isSpace(data[k]) || isDelim(data[k])
}

// --- Analyseur d'objets ---

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0
}

func isDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

type parser struct {
	b   []byte
	pos int
}

func (p *parser) skipSpace() {
	for p.pos < len(p.b) {
		switch c := p.b[p.pos]; {
		case isSpace(c):
			p.pos++
		case c == '%':
			for p.pos < len(p.b) && p.b[p.pos] != '\n' && p.b[p.pos] != '\r' {
				p.pos++
			}
		default:
			return
		}
	}
}

// token lit un mot « régulier » (ni blanc ni délimiteur).
func (p *parser) token() string {
	start := p.pos
	for p.pos < len(p.b) && !isSpace(p.b[p.pos]) && !isDelim(p.b[p.pos]) {
		p.pos++
	}
	return string(p.b[start:p.pos])
}

func (p *parser) keyword() (string, error) {
	p.skipSpace()
	t := p.token()
	if t == "" {
		return "", errors.New("mot-clé attendu")
	}
	return t, nil
}

// value lit une valeur : entier, réel, nom, chaîne, tableau, dictionnaire,
// référence. Les chaînes sont lues puis ignorées.
func (p *parser) value(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errLimit
	}
	p.skipSpace()
	if p.pos >= len(p.b) {
		return nil, io.ErrUnexpectedEOF
	}
	switch c := p.b[p.pos]; c {
	case '/':
		p.pos++
		return name(unescapeName(p.token())), nil
	case '<':
		if p.pos+1 < len(p.b) && p.b[p.pos+1] == '<' {
			p.pos += 2
			return p.dict(depth)
		}
		end := bytes.IndexByte(p.b[p.pos:], '>')
		if end < 0 {
			return nil, io.ErrUnexpectedEOF
		}
		p.pos += end + 1
		return "", nil
	case '[':
		p.pos++
		arr := []any{}
		for {
			p.skipSpace()
			if p.pos >= len(p.b) {
				return nil, io.ErrUnexpectedEOF
			}
			if p.b[p.pos] == ']' {
				p.pos++
				return arr, nil
			}
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
	case '(':
		return "", p.skipString()
	case ')', '>', ']', '{', '}':
		return nil, fmt.Errorf("délimiteur inattendu %q", c)
	}
	t := p.token()
	if t == "" {
		return nil, errors.New("jeton vide")
	}
	if n, err := strconv.Atoi(t); err == nil {
		// Référence « n g R » ?
		save := p.pos
		p.skipSpace()
		if g := p.token(); g != "" {
			if gn, err := strconv.Atoi(g); err == nil && gn >= 0 && n >= 0 {
				p.skipSpace()
				if p.pos < len(p.b) && p.b[p.pos] == 'R' &&
					(p.pos+1 >= len(p.b) || isSpace(p.b[p.pos+1]) || isDelim(p.b[p.pos+1])) {
					p.pos++
					return ref{num: n, gen: gn}, nil
				}
			}
		}
		p.pos = save
		return n, nil
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		return f, nil
	}
	switch t {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	return nil, fmt.Errorf("mot-clé inattendu %q", t)
}

func (p *parser) dict(depth int) (any, error) {
	d := dict{}
	for {
		p.skipSpace()
		if p.pos >= len(p.b) {
			return nil, io.ErrUnexpectedEOF
		}
		if p.b[p.pos] == '>' {
			if p.pos+1 < len(p.b) && p.b[p.pos+1] == '>' {
				p.pos += 2
				return d, nil
			}
			return nil, errors.New("dictionnaire mal fermé")
		}
		k, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		key, ok := k.(name)
		if !ok {
			return nil, errors.New("clé de dictionnaire invalide")
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		d[string(key)] = v
	}
}

func (p *parser) skipString() error {
	nest := 0
	for p.pos < len(p.b) {
		switch p.b[p.pos] {
		case '\\':
			p.pos++
		case '(':
			nest++
		case ')':
			nest--
			if nest == 0 {
				p.pos++
				return nil
			}
		}
		p.pos++
	}
	return io.ErrUnexpectedEOF
}

func unescapeName(s string) string {
	if !strings.Contains(s, "#") {
		return s
	}
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}
