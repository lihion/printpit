# Licences des composants tiers

Printpit est distribué sous licence [MIT](LICENSE). Ce fichier recense les composants tiers
qui accompagnent les images Docker. Le tableau des modules Go est généré par
`scripts/check-licenses --write` (la CI échoue s'il est périmé ou si une licence sort de la
liste autorisée : MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC, MPL-2.0). Les textes de
licence complets des modules Go liés (et de la bibliothèque standard Go) et des paquets npm
embarqués sont dans le dossier [`licenses/`](licenses), généré par le même script (qui échoue s'il
manque un texte) et copié sous `/licenses/` dans les deux images.

## 1. Image `latest` et `full` : modules Go liés au binaire

Modules réellement liés à `cmd/printpit` (`go list -deps`), hors bibliothèque standard Go
(BSD-3-Clause, The Go Authors).

<!-- go-modules:begin -->
| Module | Version | Licence |
| --- | --- | --- |
| `github.com/OpenPrinting/goipp` | v1.2.0 | BSD-2-Clause |
| `github.com/boombuler/barcode` | v1.1.1 | MIT |
| `github.com/dustin/go-humanize` | v1.1.0 | MIT |
| `github.com/golang/freetype` | v0.0.0-20170609003504-e2365dfdc4a0 | FTL (double licence FTL ou GPL-2.0+, FTL retenue) |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause |
| `github.com/gosnmp/gosnmp` | v1.47.0 | BSD-3-Clause |
| `github.com/ingridhq/gg` | v1.4.2 | MIT |
| `github.com/ingridhq/maxicode` | v1.5.1 | MIT |
| `github.com/ingridhq/zebrash` | v1.38.0 | MIT |
| `github.com/miekg/dns` | v1.1.41 | BSD-3-Clause |
| `github.com/oklog/ulid/v2` | v2.1.2 | Apache-2.0 |
| `github.com/remyoudompheng/bigfft` | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause |
| `golang.org/x/image` | v0.48.0 | BSD-3-Clause |
| `golang.org/x/net` | v0.0.0-20210423184538-5f58ad60dda6 | BSD-3-Clause |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause |
| `golang.org/x/text` | v0.44.0 | BSD-3-Clause |
| `gopkg.in/yaml.v3` | v3.0.1 | Apache-2.0 |
| `modernc.org/libc` | v1.80.1 | BSD-3-Clause |
| `modernc.org/mathutil` | v1.7.1 | BSD-3-Clause |
| `modernc.org/memory` | v1.12.1 | BSD-3-Clause |
| `modernc.org/sqlite` | v1.63.0 | BSD-3-Clause |
<!-- go-modules:end -->

Précisions :

- **Police Go Mono** : le rendu ESC/POS embarque `golang.org/x/image/font/gofont/gomono`. Cette
  police (Bigelow & Holmes) est publiée dans le module `golang.org/x/image` sous la même licence
  que le projet Go, BSD-3-Clause : elle est donc couverte par la ligne `golang.org/x/image`
  ci-dessus (le texte figure aussi dans `font/gofont/ttfs/README` du module).
- **`github.com/golang/freetype`** : double licence au choix, FreeType License (FTL, de type BSD
  avec clause de mention) ou GPL-2.0 ou ultérieure. Printpit retient la FTL ; c'est la seule
  exception à la liste autorisée, codée explicitement dans `scripts/check-licenses`.
- **`modernc.org/sqlite`** : BSD-3-Clause ; le code SQLite qu'il embarque est dans le domaine
  public, et le module livre ses propres avis tiers (`LICENSE-3RD-PARTY.md`, dont sqlite-vec,
  MIT).
- **`github.com/ingridhq/zebrash`** (MIT) est utilisé via une copie locale modifiée,
  [`third_party/zebrash`](third_party/zebrash/PRINTPIT.md), intégrée au module de Printpit :
  les deux polices « custom » de l'amont, une Helvetica Bold Condensed d'Adobe et une police
  GS d'origine non précisée, sans licence de redistribution, y sont remplacées par
  `PrintpitZPL0-Bold` et `PrintpitZPLGS`, dérivées de Roboto Condensed (SIL Open Font
  License 1.1, Copyright 2011 The Roboto Project Authors) et générées par
  `scripts/build-zpl-fonts`. Les polices DejaVu Sans Mono (et Bold) restent celles de l'amont,
  sous licence Bitstream Vera (modifications DejaVu dans le domaine public). Les textes de ces
  deux licences sont dans `licenses/go/github.com/ingridhq/zebrash/licenses/`.
- Le module `gopkg.in/yaml.v3` est sous Apache-2.0 (certaines parties sous MIT) ; le fichier
  `NOTICE` du module est conservé dans le cache de modules Go.

## 2. IHM embarquée : dépendances npm livrées dans le binaire

Seul le code réellement embarqué dans l'IHM (`internal/webui/dist`) est listé ; les outils de
construction (Vite, le plugin Svelte, le compilateur Svelte) n'en font pas partie.

| Paquet | Version | Licence | Rôle |
| --- | --- | --- | --- |
| `svelte` (runtime) | 5.59.1 | MIT | framework de l'IHM (code d'exécution compilé dans le bundle) |
| `clsx` | 2.1.1 | MIT | dépendance du runtime Svelte |
| `esm-env` | 1.2.2 | MIT | dépendance du runtime Svelte |
| `pdfjs-dist` | 6.5.438 | Apache-2.0 | rendu des PDF dans le navigateur (bibliothèque et worker) |

Les versions sont celles de `web/package-lock.json`.

## 3. Image `full` : Ghostscript et GhostPCL (hors binaire Printpit)

L'image `full` ajoute `gs` et `gpcl6`, compilés depuis l'archive officielle
[ghostpdl-10.08.0](https://github.com/ArtifexSoftware/ghostpdl-downloads/releases/download/gs10080/ghostpdl-10.08.0.tar.gz)
(Artifex Software). Ils sont lancés comme programmes externes par Printpit, qui n'est pas lié à
leur code. Ghostscript et GhostPCL sont sous **AGPL-3.0-or-later** : l'image `full` est donc
étiquetée `MIT AND AGPL-3.0-or-later`. Les sources de la version exacte sont à l'adresse
ci-dessus ; les textes de licence sont dans l'image, sous `/opt/ghostpdl/share/licenses/`.

Bibliothèques compilées statiquement dans `gs` et `gpcl6` (copies fournies dans l'archive
ghostpdl ; options `configure` dans le `Dockerfile`) :

| Composant | Licence | Fichier dans l'image |
| --- | --- | --- |
| Ghostscript / GhostPDL (GPL Ghostscript) | AGPL-3.0-or-later | `ghostpdl.LICENSE`, `AGPL-3.0.COPYING` |
| GhostPCL (dont polices PCL embarquées) | AGPL-3.0-or-later | `ghostpcl.LICENSE`, `AGPL-3.0.COPYING` |
| FreeType | FreeType License (FTL) ou GPL-2.0, FTL retenue | `freetype.LICENSE.TXT`, `freetype.FTL.TXT` |
| libjpeg (Independent JPEG Group, v10) | licence IJG | `libjpeg-ijg.README` |
| libpng | PNG Reference Library License v2 | `libpng.LICENSE` |
| zlib | zlib License | `zlib.LICENSE` |
| Little CMS (lcms2mt) | MIT | `lcms2.COPYING` |
| OpenJPEG | BSD-2-Clause | `openjpeg.LICENSE` |
| jbig2dec | AGPL-3.0-or-later | `jbig2dec.LICENSE`, `AGPL-3.0.COPYING` |
| Brotli | MIT | `brotli.LICENSE` |
| DroidSansFallback (police de repli) | Apache-2.0 | `droid-sans-fallback.NOTICE` |
| CMaps Adobe (`Resource/CMap`) | BSD-3-Clause (Adobe) | `adobe-cmap.NOTICE` |
| Polices URW++ (Base 35, `Resource/Font`) | AGPL-3.0 avec exception pour l'inclusion dans les documents PostScript/PDF | `ghostpdl.LICENSE` |

Mention exigée par la licence IJG : ce logiciel est basé en partie sur le travail de
l'Independent JPEG Group.

Composants de l'archive ghostpdl non compilés dans cette image (désactivés à la configuration
ou propres à d'autres pilotes) : Tesseract, Leptonica, libtiff, jpegxr, expat, URF, CUPS, IJS.

Image de base `alpine` : musl libc (MIT) et busybox (GPL-2.0) ; leurs licences sont celles des
paquets Alpine de l'image.
