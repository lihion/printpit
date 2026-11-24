package config

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// env construit une fonction getenv à partir d'une table.
func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(nil))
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

func TestLoadNetworkDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"PRINTPIT_HOSTNAME": "Mon-Hote.Example.COM"}))
	require.NoError(t, err)
	assert.Equal(t, ":631", c.IPPAddr)
	assert.Equal(t, ":515", c.LPDAddr)
	assert.Equal(t, ":161", c.SNMPAddr)
	assert.True(t, c.MDNS)
	assert.Empty(t, c.MDNSIface)
	assert.Empty(t, c.TLSCert)
	assert.Empty(t, c.TLSKey)
	assert.Equal(t, "public", c.SNMPCommunity)
	assert.Equal(t, "mon-hote", c.Hostname)
	assert.Equal(t, "printpit", c.MDNSHost)

	c, err = Load(env(map[string]string{"PRINTPIT_MDNS_HOST": "Imprimantes"}))
	require.NoError(t, err)
	assert.Equal(t, "imprimantes", c.MDNSHost)
	for _, bad := range []string{"a.b", "-a", "a-", "a b", "é", "a_b", strings.Repeat("a", 64)} {
		_, err = Load(env(map[string]string{"PRINTPIT_MDNS_HOST": bad}))
		assert.ErrorContains(t, err, "PRINTPIT_MDNS_HOST", bad)
	}

	c, err = Load(env(nil))
	require.NoError(t, err)
	assert.NotEmpty(t, c.Hostname)
	assert.NotContains(t, c.Hostname, ".")

	c, err = Load(env(map[string]string{"PRINTPIT_MDNS": "false", "PRINTPIT_LPD_ADDR": "", "PRINTPIT_IPP_ADDR": ":6310"}))
	require.NoError(t, err)
	assert.False(t, c.MDNS)
	assert.Empty(t, c.LPDAddr, "adresse définie et vide = désactivé")
	assert.Equal(t, ":515", mustLoad(t, env(nil)).LPDAddr, "non définie = défaut")
	assert.Equal(t, ":6310", c.IPPAddr)

	_, err = Load(env(map[string]string{"PRINTPIT_MDNS": "peut-être"}))
	require.ErrorContains(t, err, "PRINTPIT_MDNS")
}

func mustLoad(t *testing.T, l func(string) (string, bool)) Config {
	t.Helper()
	c, err := Load(l)
	require.NoError(t, err)
	return c
}

func TestConfigRenderDefaults(t *testing.T) {
	c := mustLoad(t, env(nil))
	assert.Equal(t, 2, c.RenderWorkers)
	assert.Equal(t, 30*time.Second, c.RenderTimeout)
	assert.Equal(t, 200, c.RenderMaxPages)
	assert.Equal(t, 150, c.RenderDPI)

	c = mustLoad(t, env(map[string]string{
		"PRINTPIT_RENDER_WORKERS":   "4",
		"PRINTPIT_RENDER_TIMEOUT":   "1m",
		"PRINTPIT_RENDER_MAX_PAGES": "10",
		"PRINTPIT_RENDER_DPI":       "300",
	}))
	assert.Equal(t, 4, c.RenderWorkers)
	assert.Equal(t, time.Minute, c.RenderTimeout)
	assert.Equal(t, 10, c.RenderMaxPages)
	assert.Equal(t, 300, c.RenderDPI)
}

// PRINTPIT_RENDER_DPI est borné à [24, 600] ; les bornes sont acceptées.
func TestConfigRenderDPIBounds(t *testing.T) {
	for _, v := range []int{24, 600} {
		c := mustLoad(t, env(map[string]string{"PRINTPIT_RENDER_DPI": strconv.Itoa(v)}))
		assert.Equal(t, v, c.RenderDPI)
	}
	_, err := Load(env(map[string]string{"PRINTPIT_RENDER_DPI": "601"}))
	assert.ErrorContains(t, err, "[24, 600]")
}

func TestConfigRenderInvalid(t *testing.T) {
	for key, values := range map[string][]string{
		"PRINTPIT_RENDER_WORKERS":   {"0", "-1", "abc"},
		"PRINTPIT_RENDER_TIMEOUT":   {"0", "0s", "-1s", "abc"},
		"PRINTPIT_RENDER_MAX_PAGES": {"0", "-3", "x"},
		"PRINTPIT_RENDER_DPI":       {"0", "-150", "1.5", "23", "601", "100000"},
	} {
		for _, v := range values {
			_, err := Load(env(map[string]string{key: v}))
			assert.ErrorContains(t, err, key, v)
		}
	}
}
