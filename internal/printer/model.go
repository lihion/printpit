// Package printer définit le modèle des imprimantes virtuelles.
package printer

import (
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/google/uuid"
)

// ErrNotFound signale une imprimante (ou ressource liée) introuvable.
// Le store l'alias (store.ErrNotFound = printer.ErrNotFound) pour éviter un cycle d'import.
var ErrNotFound = errors.New("introuvable")

// ErrInvalid est la sentinelle des erreurs de validation (errors.Is) ; le
// message de Validate reste inchangé.
var ErrInvalid = errors.New("imprimante invalide")

// invalidError enveloppe les erreurs agrégées de Validate sans en changer le message.
type invalidError struct{ err error }

func (e invalidError) Error() string        { return e.err.Error() }
func (e invalidError) Unwrap() error        { return e.err }
func (e invalidError) Is(target error) bool { return target == ErrInvalid }

// Kind est la famille d'imprimante.
type Kind string

const (
	KindDocument Kind = "document"
	KindLabel    Kind = "label"
	KindReceipt  Kind = "receipt"
)

// Language est un langage d'impression accepté par l'imprimante.
type Language string

const (
	LangPDF        Language = "pdf"
	LangPostScript Language = "postscript"
	LangPCL        Language = "pcl"
	LangPWGRaster  Language = "pwg-raster"
	LangURF        Language = "urf"
	LangZPL        Language = "zpl"
	LangEPL        Language = "epl"
	LangESCPOS     Language = "escpos"
	LangText       Language = "text"
	LangBinary     Language = "binary"
)

// Origin indique d'où vient la définition (IHM ou fichier de configuration).
type Origin string

const (
	OriginUI     Origin = "ui"
	OriginConfig Origin = "config"
)

// Media décrit un format de support ; HeightMM à 0 signifie un rouleau continu.
type Media struct {
	Name     string  `json:"name"`
	WidthMM  float64 `json:"widthMm"`
	HeightMM float64 `json:"heightMm"`
}

// RawConfig configure le port RAW (JetDirect).
type RawConfig struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}

// ToggleConfig active ou non un protocole (IPP, LPD : utilisés au plan 2).
type ToggleConfig struct {
	Enabled bool `json:"enabled"`
}

// FaultType est un type de panne simulée.
type FaultType string

const (
	FaultOffline    FaultType = "offline"
	FaultSlow       FaultType = "slow"
	FaultMediaEmpty FaultType = "media-empty"
	FaultDoorOpen   FaultType = "door-open"
	FaultPaused     FaultType = "paused"
	FaultReject     FaultType = "reject"
	FaultHTTP500    FaultType = "http-500"
)

var validFaults = []FaultType{
	FaultOffline, FaultSlow, FaultMediaEmpty, FaultDoorOpen, FaultPaused, FaultReject, FaultHTTP500,
}

// onceForbidden liste les pannes pour lesquelles « once » n'a pas de sens.
var onceForbidden = []FaultType{FaultMediaEmpty, FaultDoorOpen, FaultPaused}

// Fault décrit une panne simulée.
type Fault struct {
	Type      FaultType `json:"type"`
	DelayMS   int       `json:"delayMs,omitempty"`   // slow
	IPPStatus string    `json:"ippStatus,omitempty"` // reject (plan 2)
	Once      bool      `json:"once"`
}

// Printer est une imprimante virtuelle.
type Printer struct {
	Slug         string       `json:"slug"`
	Name         string       `json:"name"`
	Make         string       `json:"make"`
	Model        string       `json:"model"`
	Location     string       `json:"location"`
	UUID         string       `json:"uuid"`
	Origin       Origin       `json:"origin"`
	Kind         Kind         `json:"kind"`
	Raw          RawConfig    `json:"raw"`
	IPP          ToggleConfig `json:"ipp"`
	LPD          ToggleConfig `json:"lpd"`
	MDNS         bool         `json:"mdns"`
	Languages    []Language   `json:"languages"`
	Media        []Media      `json:"media"`
	DefaultMedia string       `json:"defaultMedia"`
	Resolutions  []int        `json:"resolutions"` // dpi
	Color        bool         `json:"color"`
	Duplex       bool         `json:"duplex"`
	Fault        *Fault       `json:"fault"`
}

var (
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

	validKinds = []Kind{KindDocument, KindLabel, KindReceipt}
	validLangs = []Language{
		LangPDF, LangPostScript, LangPCL, LangPWGRaster, LangURF,
		LangZPL, LangEPL, LangESCPOS, LangText, LangBinary,
	}

	// configNamespace est l'espace de noms fixe des UUIDv5 d'imprimantes issues de la configuration.
	configNamespace = uuid.MustParse("6f1c2a3e-8b4d-5e6f-9a0b-1c2d3e4f5a6b")
)

// ConfigUUID dérive un UUID stable (v5) du slug d'une imprimante.
func ConfigUUID(slug string) string {
	return uuid.NewSHA1(configNamespace, []byte(slug)).String()
}

// Validate vérifie la cohérence de l'imprimante et agrège toutes les erreurs.
func (p Printer) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !slugRe.MatchString(p.Slug) {
		add("slug invalide %q : attendu %s", p.Slug, slugRe.String())
	}
	if p.Name == "" {
		add("name : le nom est obligatoire")
	}
	if !slices.Contains(validKinds, p.Kind) {
		add("kind invalide %q : attendu document, label ou receipt", p.Kind)
	}
	if p.Raw.Enabled && (p.Raw.Port < 1024 || p.Raw.Port > 65535) {
		add("raw.port invalide %d : attendu entre 1024 et 65535", p.Raw.Port)
	}
	if len(p.Languages) == 0 {
		add("languages : au moins un langage est requis")
	}
	for _, l := range p.Languages {
		if !slices.Contains(validLangs, l) {
			add("languages : langage inconnu %q", l)
		}
	}
	for i, m := range p.Media {
		if m.Name == "" {
			add("media[%d].name : le nom est obligatoire", i)
		}
		if m.WidthMM <= 0 {
			add("media[%d].widthMm invalide %v : doit être > 0", i, m.WidthMM)
		}
		if m.HeightMM < 0 {
			add("media[%d].heightMm invalide %v : doit être >= 0", i, m.HeightMM)
		}
	}
	if !slices.ContainsFunc(p.Media, func(m Media) bool { return m.Name == p.DefaultMedia }) {
		add("defaultMedia %q : absent de la liste media", p.DefaultMedia)
	}
	if len(p.Resolutions) == 0 {
		add("resolutions : au moins une résolution est requise")
	}
	for _, r := range p.Resolutions {
		if r <= 0 {
			add("resolutions : valeur invalide %d", r)
		}
	}
	if p.Fault != nil {
		if p.Fault.Once && slices.Contains(onceForbidden, p.Fault.Type) {
			add("fault.once : non applicable au type %q (le travail retenu ne serait jamais libéré)", p.Fault.Type)
		}
		if !slices.Contains(validFaults, p.Fault.Type) {
			add("fault.type invalide %q", p.Fault.Type)
		}
		if p.Fault.Type == FaultSlow && p.Fault.DelayMS <= 0 {
			add("fault.delayMs : doit être > 0 pour une panne « slow »")
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return invalidError{err: errors.Join(errs...)}
}
