package pdfinfo

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// obj est un objet indirect à écrire dans un PDF de test.
type obj struct {
	num  int
	body string // contenu entre « obj » et « endobj » (flux compris)
}

// builder fabrique des PDF classiques, avec mises à jour incrémentales.
type builder struct {
	buf      bytes.Buffer
	lastXref int
	offsets  map[int]int
}

func newBuilder() *builder {
	b := &builder{offsets: map[int]int{}}
	b.buf.WriteString("%PDF-1.7\n")
	return b
}

func (b *builder) writeObjects(objs ...obj) {
	for _, o := range objs {
		b.offsets[o.num] = b.buf.Len()
		fmt.Fprintf(&b.buf, "%d 0 obj\n%s\nendobj\n", o.num, o.body)
	}
}

// writeXref écrit une section xref couvrant les objets donnés, puis le trailer.
func (b *builder) writeXref(extraTrailer string, objs ...obj) {
	start := b.buf.Len()
	b.buf.WriteString("xref\n")
	if b.lastXref == 0 {
		b.buf.WriteString("0 1\n0000000000 65535 f \n")
	}
	maxNum := 0
	for _, o := range objs {
		fmt.Fprintf(&b.buf, "%d 1\n%010d 00000 n \n", o.num, b.offsets[o.num])
		maxNum = max(maxNum, o.num)
	}
	trailer := fmt.Sprintf("<< /Size %d /Root 1 0 R %s", maxNum+1, extraTrailer)
	if b.lastXref > 0 {
		trailer += fmt.Sprintf(" /Prev %d", b.lastXref)
	}
	fmt.Fprintf(&b.buf, "trailer\n%s >>\nstartxref\n%d\n%%%%EOF\n", trailer, start)
	b.lastXref = start
}

func pagesObjs(n int) []obj {
	kids := make([]string, n)
	objs := []obj{{1, "<< /Type /Catalog /Pages 2 0 R >>"}}
	for i := range n {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i)
	}
	objs = append(objs, obj{2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)})
	for i := range n {
		objs = append(objs, obj{3 + i, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] >>"})
	}
	return objs
}

func classicPDF(n int) []byte {
	b := newBuilder()
	objs := pagesObjs(n)
	b.writeObjects(objs...)
	b.writeXref("", objs...)
	return b.buf.Bytes()
}

func deflate(t *testing.T, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zlib.NewWriter(&out)
	_, err := zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return out.Bytes()
}

// pngUp applique le prédicteur PNG « Up » (tag 2) ligne par ligne.
func pngUp(data []byte, columns int) []byte {
	var out []byte
	prev := make([]byte, columns)
	for i := 0; i < len(data); i += columns {
		row := data[i : i+columns]
		out = append(out, 2)
		for j := range row {
			out = append(out, row[j]-prev[j])
		}
		prev = row
	}
	return out
}

// objStmPDF fabrique un PDF 1.5 : catalogue, arbre et pages dans un flux
// d'objets, table xref sous forme de flux Flate avec prédicteur PNG.
func objStmPDF(t *testing.T, n int) []byte {
	t.Helper()
	objs := pagesObjs(n)
	var header, body strings.Builder
	for _, o := range objs {
		fmt.Fprintf(&header, "%d %d ", o.num, body.Len())
		body.WriteString(o.body + "\n")
	}
	first := header.Len()
	objStm := deflate(t, []byte(header.String()+body.String()))

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	objStmNum := len(objs) + 1
	objStmOff := buf.Len()
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /ObjStm /N %d /First %d /Filter /FlateDecode /Length %d >>\nstream\n",
		objStmNum, len(objs), first, len(objStm))
	buf.Write(objStm)
	buf.WriteString("\nendstream\nendobj\n")

	xrefNum := objStmNum + 1
	xrefOff := buf.Len()
	// Lignes de 7 octets : W [1 4 2].
	var rows []byte
	rows = append(rows, 0, 0, 0, 0, 0, 0xff, 0xff) // objet 0 libre
	for i := range objs {
		rows = append(rows, 2, 0, 0, byte(objStmNum>>8), byte(objStmNum), 0, byte(i))
	}
	rows = append(rows, 1, byte(objStmOff>>24), byte(objStmOff>>16), byte(objStmOff>>8), byte(objStmOff), 0, 0)
	rows = append(rows, 1, byte(xrefOff>>24), byte(xrefOff>>16), byte(xrefOff>>8), byte(xrefOff), 0, 0)
	xrefData := deflate(t, pngUp(rows, 7))
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 7 >> /Length %d >>\nstream\n",
		xrefNum, xrefNum+1, len(xrefData))
	buf.Write(xrefData)
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return buf.Bytes()
}

func count(t *testing.T, data []byte) (int, error) {
	t.Helper()
	return PageCount(bytes.NewReader(data), int64(len(data)))
}

func TestPageCountClassicXref(t *testing.T) {
	data := classicPDF(3)
	n, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	n, err = count(t, data)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
}

func TestPageCountXrefStreamObjStm(t *testing.T) {
	data := objStmPDF(t, 5)
	// Le chemin structuré doit réussir seul : les pages ne sont pas en clair.
	n, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	n, err = count(t, data)
	require.NoError(t, err)
	assert.Equal(t, 5, n)
}

func TestPageCountIncrementalUpdate(t *testing.T) {
	b := newBuilder()
	objs := pagesObjs(3)
	b.writeObjects(objs...)
	b.writeXref("", objs...)
	// Révision : une page de plus, arbre mis à jour.
	updated := []obj{
		{2, "<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R 6 0 R] /Count 4 >>"},
		{6, "<< /Type /Page /Parent 2 0 R >>"},
	}
	b.writeObjects(updated...)
	b.writeXref("", updated...)
	data := b.buf.Bytes()

	n, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	assert.Equal(t, 4, n)
}

func TestPageCountBrokenXrefFallback(t *testing.T) {
	data := classicPDF(3)
	i := bytes.LastIndex(data, []byte("startxref\n"))
	broken := append(append([]byte{}, data[:i]...), []byte("startxref\n99999999\n%%EOF\n")...)

	_, _, err := countStructured(bytes.NewReader(broken), int64(len(broken)))
	require.Error(t, err)
	n, err := count(t, broken)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
}

func TestPageCountTruncated(t *testing.T) {
	// Coupé avant la table xref : seul le repli texte peut compter.
	data := classicPDF(3)
	cut := data[:bytes.Index(data, []byte("xref\n"))]
	n, err := count(t, cut)
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	// Coupé au milieu du flux xref : les pages restent dans le flux d'objets.
	data = objStmPDF(t, 5)
	cut = data[:len(data)-40]
	n, err = count(t, cut)
	require.NoError(t, err)
	assert.Equal(t, 5, n)

	// Coupé au milieu du flux d'objets : on ne peut rien compter, pas de panique.
	n, err = count(t, data[:len(data)/3])
	assert.Equal(t, 0, n)
	assert.Error(t, err)
}

func TestPageCountCycle(t *testing.T) {
	// L'arbre se contient lui-même et n'a pas de /Count : le parcours doit
	// détecter le cycle, puis le repli compte l'unique page.
	b := newBuilder()
	objs := []obj{
		{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		{2, "<< /Type /Pages /Kids [2 0 R 3 0 R] >>"},
		{3, "<< /Type /Page /Parent 2 0 R >>"},
	}
	b.writeObjects(objs...)
	b.writeXref("", objs...)
	data := b.buf.Bytes()

	_, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
	require.Error(t, err)
	n, err := count(t, data)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestPageCountEncryptedUsesRawTextOnly(t *testing.T) {
	// /Count ment (99) : un PDF chiffré n'est compté que sur le texte brut.
	b := newBuilder()
	objs := []obj{
		{1, "<< /Type /Catalog /Pages 2 0 R >>"},
		{2, "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 99 >>"},
		{3, "<< /Type /Page /Parent 2 0 R >>"},
		{4, "<< /Type/Page /Parent 2 0 R >>"},
	}
	b.writeObjects(objs...)
	b.writeXref("/Encrypt 9 0 R", objs...)
	n, err := count(t, b.buf.Bytes())
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestPageCountNoPages(t *testing.T) {
	for name, data := range map[string][]byte{
		"vide":        {},
		"texte":       []byte("pas un PDF du tout"),
		"entête":      []byte("%PDF-1.4\n"),
		"pagesSeules": []byte("<< /Type /Pages /Count 3 >>"),
	} {
		n, err := count(t, data)
		assert.Equal(t, 0, n, name)
		assert.Error(t, err, name)
	}
}

func TestPageCountInflateBomb(t *testing.T) {
	// Flux d'objets qui s'inflate au-delà du plafond : ignoré, sans exploser.
	huge := deflate(t, bytes.Repeat([]byte{' '}, maxInflate+1<<20))
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	fmt.Fprintf(&buf, "5 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode /Length %d >>\nstream\n", len(huge))
	buf.Write(huge)
	buf.WriteString("\nendstream\nendobj\n")
	n, err := count(t, buf.Bytes())
	assert.Equal(t, 0, n)
	assert.Error(t, err)
}

func TestPageCountReferencePDFs(t *testing.T) {
	for file, want := range map[string]int{
		"classic-3p.pdf":    3,
		"objstm-5p.pdf":     5,
		"linearized-3p.pdf": 3,
	} {
		data, err := os.ReadFile("testdata/" + file)
		require.NoError(t, err, file)
		n, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
		require.NoError(t, err, file)
		assert.Equal(t, want, n, file)
		n, err = count(t, data)
		require.NoError(t, err, file)
		assert.Equal(t, want, n, file)
	}
}

func TestPageCountPrevCycle(t *testing.T) {
	b := newBuilder()
	objs := pagesObjs(3)
	b.writeObjects(objs...)
	b.lastXref = b.buf.Len() // /Prev pointe sur la section elle-même
	b.writeXref("", objs...)
	data := b.buf.Bytes()
	_, _, err := countStructured(bytes.NewReader(data), int64(len(data)))
	require.Error(t, err)
	n, err := count(t, data)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
}

func TestDecodeStreamInflateCap(t *testing.T) {
	huge := deflate(t, bytes.Repeat([]byte{0}, maxInflate+1<<20))
	d := &doc{r: bytes.NewReader(huge), size: int64(len(huge))}
	_, err := d.decodeStream(dict{"Filter": name("FlateDecode")}, 0)
	require.Error(t, err)
}

func TestPngUnpredictRowCap(t *testing.T) {
	_, err := pngUnpredict([]byte{0, 0}, maxRowLen+1, 1, 8)
	require.Error(t, err)
}
