# Fixtures raster réelles

Produites par Ghostscript 10.08.0 (paquet `ghostscript` d'Alpine 3) à 75 dpi
depuis `page.ps` (page de 200 × 100 pt : moitié gauche rouge, quart haut droit
bleu, reste blanc ; soit 208 × 104 pixels).

```sh
docker run --rm -v "$PWD":/o alpine:3 sh -c 'apk add -q ghostscript && cd /o &&
  gs -q -dSAFER -dBATCH -dNOPAUSE -r75 -sDEVICE=pwgraster -sOutputFile=page-black.pwg page.ps &&
  gs -q -dSAFER -dBATCH -dNOPAUSE -r75 -sDEVICE=pwgraster -dcupsColorSpace=19 -dcupsBitsPerColor=8 -sOutputFile=page-rgb.pwg page.ps &&
  gs -q -dSAFER -dBATCH -dNOPAUSE -r75 -sDEVICE=urfrgb -sOutputFile=page-rgb.urf page.ps &&
  gs -q -dSAFER -dBATCH -dNOPAUSE -r75 -sDEVICE=urfgray -sOutputFile=page-gray.urf page.ps &&
  chown -R <uid>:<gid> /o'
```

- `page-black.pwg` : PWG, noir 1 bit (K), tramé ;
- `page-rgb.pwg` : PWG, sRGB 24 bits ;
- `page-rgb.urf` : URF, RGB 24 bits (nombre de pages écrit à 0 par Ghostscript) ;
- `page-gray.urf` : URF, niveaux de gris 8 bits.
