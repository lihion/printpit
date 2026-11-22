// Commande printpit : imprimante virtuelle qui capture les travaux d'impression.
package main

import (
	"fmt"
	"os"

	"github.com/printpit/printpit/internal/config"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "printpit : configuration invalide : %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "printpit : données dans %s, IHM sur %s\n", cfg.DataDir, cfg.UIAddr)
}
