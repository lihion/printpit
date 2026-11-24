package render

import (
	"image"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Les runes absentes de la police ne doivent pas faire grossir le cache de
// glyphes : une entrée hostile peut en contenir des millions de distinctes.
func TestGlyphCacheIgnoresMissingRunes(t *testing.T) {
	glyphMu.Lock()
	before := len(glyphs)
	glyphMu.Unlock()

	dst := image.NewGray(image.Rect(0, 0, 64, 16))
	// Zone d'usage privé (U+E000–U+F8FF) : absente de Go Mono.
	for r := rune(0xE000); r < 0xE000+5000; r++ {
		Text(dst, 0, 0, string(r), 1, 1, false)
	}

	glyphMu.Lock()
	defer glyphMu.Unlock()
	assert.Equal(t, before, len(glyphs), "runes absentes mises en cache")
}
