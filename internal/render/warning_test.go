package render_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/render"
)

func TestNameListBoundedAndPrintable(t *testing.T) {
	var l render.NameList
	assert.True(t, l.Empty())
	l.Add("ESC \x01")
	l.Add("ESC \x01")
	for i := range 30 {
		l.Add(strings.Repeat("x", i+1))
	}
	assert.True(t, l.Overflow())
	assert.Equal(t, render.MaxListed, strings.Count(l.Join(), ",")+1)
	assert.True(t, strings.HasPrefix(l.Join(), "ESC ?, x, "), l.Join())
}

func TestNewWarning(t *testing.T) {
	assert.NoError(t, render.NewWarning(true, "", ""))
	err := render.NewWarning(true, "a", "", "b")
	var w *render.Warning
	require.ErrorAs(t, err, &w)
	assert.Equal(t, "a ; b …", w.Msg)
	require.ErrorAs(t, render.NewWarning(false, "a"), &w)
	assert.Equal(t, "a", w.Msg)
}
