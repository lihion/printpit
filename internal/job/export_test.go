package job

import "io"

// SetPDFPageCount remplace le compteur de pages PDF le temps d'un test ;
// la fonction renvoyée rétablit le compteur d'origine.
func SetPDFPageCount(f func(io.ReaderAt, int64) (int, error)) (restore func()) {
	prev := pdfPageCount
	pdfPageCount = f
	return func() { pdfPageCount = prev }
}
