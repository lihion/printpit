// Package config lit la configuration de Printpit depuis les variables d'environnement.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config regroupe les paramètres de l'application.
type Config struct {
	DataDir        string        // PRINTPIT_DATA
	UIAddr         string        // PRINTPIT_UI_ADDR
	ConfigFile     string        // PRINTPIT_CONFIG
	UIAuthUser     string        // partie avant ':' de PRINTPIT_UI_AUTH
	UIAuthPass     string        // partie après le premier ':' de PRINTPIT_UI_AUTH
	RawIdleTimeout time.Duration // PRINTPIT_RAW_IDLE_TIMEOUT
	MaxJobs        int           // PRINTPIT_MAX_JOBS
	MaxAge         time.Duration // PRINTPIT_MAX_AGE (0 = désactivé)
	MaxJobSize     int64         // PRINTPIT_MAX_JOB_SIZE, en octets

	IPPAddr       string // PRINTPIT_IPP_ADDR (vide = IPP/IPPS désactivé)
	LPDAddr       string // PRINTPIT_LPD_ADDR (vide = LPD désactivé)
	SNMPAddr      string // PRINTPIT_SNMP_ADDR (vide = SNMP désactivé)
	MDNS          bool   // PRINTPIT_MDNS
	MDNSIface     string // PRINTPIT_MDNS_IFACE (vide = toutes les interfaces multicast)
	MDNSHost      string // PRINTPIT_MDNS_HOST : nom mDNS « <nom>.local » annoncé (défaut : printpit)
	Hostname      string // PRINTPIT_HOSTNAME, sans domaine et en minuscules (défaut : os.Hostname())
	TLSCert       string // PRINTPIT_TLS_CERT (vide = certificat auto-signé)
	TLSKey        string // PRINTPIT_TLS_KEY
	SNMPCommunity string // PRINTPIT_SNMP_COMMUNITY

	RenderWorkers  int           // PRINTPIT_RENDER_WORKERS : rendus simultanés
	RenderTimeout  time.Duration // PRINTPIT_RENDER_TIMEOUT : délai maximal d'un rendu
	RenderMaxPages int           // PRINTPIT_RENDER_MAX_PAGES : pages rendues au plus par travail
	RenderDPI      int           // PRINTPIT_RENDER_DPI : résolution maximale des aperçus
}

var mdnsHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Load construit la configuration à partir de lookup (os.LookupEnv) ; une
// valeur vide donne la valeur par défaut (sauf pour les adresses d'écoute :
// définie et vide = service désactivé), une valeur invalide donne une erreur
// nommant la variable.
func Load(lookup func(string) (string, bool)) (Config, error) {
	getenv := func(k string) string { v, _ := lookup(k); return v }
	c := Config{
		DataDir:    orDefault(getenv("PRINTPIT_DATA"), "/data"),
		UIAddr:     orDefault(getenv("PRINTPIT_UI_ADDR"), ":8631"),
		ConfigFile: getenv("PRINTPIT_CONFIG"),
	}

	if auth := getenv("PRINTPIT_UI_AUTH"); auth != "" {
		user, pass, ok := strings.Cut(auth, ":")
		if !ok || user == "" {
			return Config{}, fmt.Errorf("PRINTPIT_UI_AUTH invalide : format attendu « utilisateur:motdepasse »")
		}
		c.UIAuthUser, c.UIAuthPass = user, pass
	}

	var err error
	if c.RawIdleTimeout, err = duration(getenv, "PRINTPIT_RAW_IDLE_TIMEOUT", 3*time.Second); err != nil {
		return Config{}, err
	}
	if c.MaxAge, err = duration(getenv, "PRINTPIT_MAX_AGE", 0); err != nil {
		return Config{}, err
	}
	if c.MaxJobs, err = integer(getenv, "PRINTPIT_MAX_JOBS", 1000); err != nil {
		return Config{}, err
	}
	size, err := integer(getenv, "PRINTPIT_MAX_JOB_SIZE", 268435456)
	if err != nil {
		return Config{}, err
	}
	c.MaxJobSize = int64(size)

	c.IPPAddr = addr(lookup, "PRINTPIT_IPP_ADDR", ":631")
	c.LPDAddr = addr(lookup, "PRINTPIT_LPD_ADDR", ":515")
	c.SNMPAddr = addr(lookup, "PRINTPIT_SNMP_ADDR", ":161")
	if c.MDNS, err = boolean(getenv, "PRINTPIT_MDNS", true); err != nil {
		return Config{}, err
	}
	c.MDNSIface = getenv("PRINTPIT_MDNS_IFACE")
	c.MDNSHost = strings.ToLower(strings.TrimSpace(orDefault(getenv("PRINTPIT_MDNS_HOST"), "printpit")))
	if !mdnsHostRe.MatchString(c.MDNSHost) {
		return Config{}, fmt.Errorf("PRINTPIT_MDNS_HOST invalide : %q (un seul label de 1 à 63 caractères [a-z0-9-], sans « - » en début ni en fin)", c.MDNSHost)
	}
	c.TLSCert = getenv("PRINTPIT_TLS_CERT")
	c.TLSKey = getenv("PRINTPIT_TLS_KEY")
	c.SNMPCommunity = orDefault(getenv("PRINTPIT_SNMP_COMMUNITY"), "public")

	if c.RenderWorkers, err = positive(getenv, "PRINTPIT_RENDER_WORKERS", 2); err != nil {
		return Config{}, err
	}
	if c.RenderTimeout, err = duration(getenv, "PRINTPIT_RENDER_TIMEOUT", 30*time.Second); err != nil {
		return Config{}, err
	}
	if c.RenderTimeout <= 0 {
		return Config{}, fmt.Errorf("PRINTPIT_RENDER_TIMEOUT invalide : %q (durée strictement positive attendue, ex. 30s)", getenv("PRINTPIT_RENDER_TIMEOUT"))
	}
	if c.RenderMaxPages, err = positive(getenv, "PRINTPIT_RENDER_MAX_PAGES", 200); err != nil {
		return Config{}, err
	}
	if c.RenderDPI, err = positive(getenv, "PRINTPIT_RENDER_DPI", 150); err != nil {
		return Config{}, err
	}
	// En deçà, les aperçus sont illisibles ; au-delà, un raster A4 couleur
	// coûte trop de mémoire et de disque par page.
	if c.RenderDPI < minRenderDPI || c.RenderDPI > maxRenderDPI {
		return Config{}, fmt.Errorf("PRINTPIT_RENDER_DPI invalide : %q (entier dans [%d, %d] attendu)", getenv("PRINTPIT_RENDER_DPI"), minRenderDPI, maxRenderDPI)
	}

	host := getenv("PRINTPIT_HOSTNAME")
	if host == "" {
		if host, err = os.Hostname(); err != nil {
			return Config{}, fmt.Errorf("nom d'hôte indéterminé (définir PRINTPIT_HOSTNAME) : %w", err)
		}
	}
	host, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	c.Hostname = host
	return c, nil
}

// Bornes de PRINTPIT_RENDER_DPI.
const (
	minRenderDPI = 24
	maxRenderDPI = 600
)

// addr lit une adresse d'écoute : variable non définie = défaut ; définie
// (même vide) = valeur telle quelle, la chaîne vide désactivant le service.
func addr(lookup func(string) (string, bool), key, def string) string {
	if v, ok := lookup(key); ok {
		return v
	}
	return def
}

// boolean lit un booléen (strconv.ParseBool).
func boolean(getenv func(string) string, key string, def bool) (bool, error) {
	v := getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s invalide : %q (booléen attendu : true ou false)", key, v)
	}
	return b, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// duration lit une durée Go ("3s") ou, à défaut, "0" ; refuse les valeurs négatives.
func duration(getenv func(string) string, key string, def time.Duration) (time.Duration, error) {
	v := getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil && v == "0" {
		return 0, nil
	}
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s invalide : %q (durée positive attendue, ex. 3s)", key, v)
	}
	return d, nil
}

// integer lit un entier positif ou nul.
func integer(getenv func(string) string, key string, def int) (int, error) {
	v := getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || int64(int(n)) != n {
		return 0, fmt.Errorf("%s invalide : %q (entier positif attendu)", key, v)
	}
	return int(n), nil
}

// positive lit un entier strictement positif.
func positive(getenv func(string) string, key string, def int) (int, error) {
	n, err := integer(getenv, key, def)
	if err == nil && n == 0 {
		err = fmt.Errorf("%s invalide : %q (entier strictement positif attendu)", key, getenv(key))
	}
	return n, err
}
