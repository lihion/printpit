// Package config lit la configuration de Printpit depuis les variables d'environnement.
package config

import (
	"fmt"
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
}

// Load construit la configuration à partir de getenv ; une valeur vide
// donne la valeur par défaut, une valeur invalide donne une erreur nommant la variable.
func Load(getenv func(string) string) (Config, error) {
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
	return c, nil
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
