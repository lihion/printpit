package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVariantFor(t *testing.T) {
	assert.Equal(t, "latest", variantFor("", ""))
	assert.Equal(t, "latest", variantFor("/usr/bin/gs", ""))
	assert.Equal(t, "latest", variantFor("", "/usr/bin/gpcl6"))
	assert.Equal(t, "full", variantFor("/usr/bin/gs", "/usr/bin/gpcl6"))
}
