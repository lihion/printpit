package tlsmux

import "crypto/x509"

func parse(der []byte) (*x509.Certificate, error) { return x509.ParseCertificate(der) }
