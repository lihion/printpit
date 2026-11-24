# PDF de référence

PDF réels produits par Ghostscript 10.08.0 (Alpine 3, paquet `ghostscript`), à partir de
PostScript inline : N fois `/Helvetica findfont 24 scalefont setfont 72 700 moveto (Page i) show showpage`.

Commandes (`a.ps` : 3 pages, `b.ps` : 5 pages) :

```
gs -q -dBATCH -dNOPAUSE -sDEVICE=pdfwrite -dCompatibilityLevel=1.4 -sOutputFile=classic-3p.pdf a.ps
gs -q -dBATCH -dNOPAUSE -sDEVICE=pdfwrite -dCompatibilityLevel=1.7 -dWriteObjStms=true -dWriteXRefStm=true -sOutputFile=objstm-5p.pdf b.ps
gs -q -dBATCH -dNOPAUSE -sDEVICE=pdfwrite -dCompatibilityLevel=1.4 -dFastWebView=true -sOutputFile=linearized-3p.pdf a.ps
```

- `classic-3p.pdf` : table xref classique, 3 pages.
- `objstm-5p.pdf` : flux xref et flux d'objets (`/XRef`, `/ObjStm`), 5 pages.
- `linearized-3p.pdf` : linéarisé (`/Linearized`), 3 pages.
