package tlsmux

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// LoadOrCreate renvoie la configuration TLS du serveur. Si certFile et keyFile
// sont fournis, ils sont chargés tels quels ; un seul des deux est une erreur.
// extraNames s'ajoute aux noms (SAN) d'un certificat généré (ex. nom mDNS).
// Sinon un certificat auto-signé est créé dans <dataDir>/tls au premier
// démarrage puis réutilisé.
func LoadOrCreate(dataDir, certFile, keyFile, hostname string, extraNames ...string) (*tls.Config, error) {
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("PRINTPIT_TLS_CERT et PRINTPIT_TLS_KEY doivent être fournis ensemble")
	}
	if certFile == "" {
		dir := filepath.Join(dataDir, "tls")
		certFile = filepath.Join(dir, "cert.pem")
		keyFile = filepath.Join(dir, "key.pem")
		_, errC := os.Stat(certFile)
		_, errK := os.Stat(keyFile)
		missing := wantedNames(hostname, extraNames)
		if errC == nil && errK == nil {
			// Certificat auto-généré existant : régénéré s'il lui manque un nom voulu.
			if m := missingNames(certFile, keyFile, missing); len(m) > 0 {
				slog.Info("certificat TLS auto-signé régénéré : noms manquants", "noms", m)
				errC = os.ErrNotExist
			}
		}
		if errC != nil || errK != nil {
			if err := generate(dir, certFile, keyFile, hostname, extraNames); err != nil {
				return nil, fmt.Errorf("génération du certificat TLS : %w", err)
			}
		}
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("chargement du certificat TLS : %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// wantedNames liste les noms (SAN) attendus d'un certificat auto-signé.
func wantedNames(hostname string, extra []string) []string {
	var names []string
	if hostname != "" {
		names = append(names, hostname, hostname+".local")
	}
	for _, n := range extra {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

// missingNames retourne les noms de want absents du certificat (illisible = tous).
func missingNames(certFile, keyFile string, want []string) []string {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil || len(pair.Certificate) == 0 {
		return want
	}
	crt, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return want
	}
	var out []string
	for _, n := range want {
		if !slices.Contains(crt.DNSNames, n) {
			out = append(out, n)
		}
	}
	return out
}

func generate(dir, certFile, keyFile, hostname string, extraNames []string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return err
	}
	names := []string{"localhost"}
	if hostname != "" {
		names = append(names, hostname, hostname+".local")
	}
	for _, n := range extraNames {
		if n != "" {
			names = append(names, n)
		}
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				ips = append(ips, ipn.IP)
			}
		}
	}
	cn := hostname
	if cn == "" {
		cn = "printpit"
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"Printpit"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              names,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, certPEM, 0o600)
}
