# Copie locale de zebrash v1.38.0

Copie du module `github.com/ingridhq/zebrash` v1.38.0 (licence MIT, fichier `LICENSE`),
intégrée au module de Printpit (pas de `go.mod` propre), ce qui
garde `go install` possible. Seules les polices et les chemins d'import changent ; le code
est celui de l'amont.

Modifications :

- `internal/assets/fonts/HelveticaBoldCondensedCustom.ttf` (police Adobe Helvetica Bold
  Condensed, sans licence de redistribution) est remplacée par `PrintpitZPL0-Bold.ttf`,
  dérivée de Roboto Condensed Bold (SIL OFL 1.1, `licenses/OFL-RobotoCondensed.txt`).
- `internal/assets/fonts/ZplGSCustom.ttf` (origine non précisée) est remplacée par
  `PrintpitZPLGS.ttf`, dessinée à partir de la police précédente (SIL OFL 1.1).
- `internal/assets/assets.go` pointe vers ces deux fichiers.
- Les imports `github.com/ingridhq/zebrash/...` deviennent
  `<module Printpit>/third_party/zebrash/...` ; `go.mod` et `go.sum` de l'amont sont retirés
  (leurs dépendances sont dans le `go.mod` de Printpit).
- Les polices DejaVu Sans Mono sont inchangées ; leur licence (Bitstream Vera, modifications
  DejaVu dans le domaine public) est ajoutée : `licenses/DejaVu-LICENSE.txt`.
- Les tests de rendu de l'amont (`parser_test.go`, `testdata/`, `Makefile`) sont retirés :
  leurs images de référence dépendent des polices d'origine.

Les deux polices se régénèrent avec `scripts/build-zpl-fonts` (source épinglée, sortie
reproductible) ; le script de génération est `fonts-src/build.py`.

Pour passer à une nouvelle version de zebrash : recopier le module, refaire les
modifications ci-dessus (notamment retirer les deux polices d'origine), mettre à jour la
version dans `VENDORED` de `scripts/check-licenses`, puis vérifier
avec `./scripts/go test ./internal/render/zpl/`.
