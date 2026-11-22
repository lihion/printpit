package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// env construit une fonction getenv à partir d'une table.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(func(string) string { return "" })
	require.NoError(t, err)
	assert.Equal(t, "/data", c.DataDir)
	assert.Equal(t, ":8631", c.UIAddr)
	assert.Equal(t, 3*time.Second, c.RawIdleTimeout)
	assert.Equal(t, 1000, c.MaxJobs)
	assert.Equal(t, time.Duration(0), c.MaxAge)
	assert.Equal(t, int64(268435456), c.MaxJobSize)
	assert.Empty(t, c.UIAuthUser)
	assert.Empty(t, c.ConfigFile)
}

func TestLoadAuthAndInvalid(t *testing.T) {
	c, err := Load(env(map[string]string{"PRINTPIT_UI_AUTH": "bob:s3:cr"}))
	require.NoError(t, err)
	assert.Equal(t, "bob", c.UIAuthUser)
	assert.Equal(t, "s3:cr", c.UIAuthPass)
	_, err = Load(env(map[string]string{"PRINTPIT_UI_AUTH": "sansdeuxpoints"}))
	assert.ErrorContains(t, err, "PRINTPIT_UI_AUTH")
	_, err = Load(env(map[string]string{"PRINTPIT_RAW_IDLE_TIMEOUT": "abc"}))
	assert.ErrorContains(t, err, "PRINTPIT_RAW_IDLE_TIMEOUT")
}
