# Génère les deux polices de remplacement de zebrash à partir de Roboto Condensed
# (SIL Open Font License 1.1) :
#   - PrintpitZPL0-Bold.ttf : police ZPL « 0 » (scalable), à la place de la
#     HelveticaBoldCondensedCustom d'origine (police Adobe, sans licence de
#     redistribution) ;
#   - PrintpitZPLGS.ttf : police ZPL « GS » (symboles A à E : ® © ™ et marques de
#     certification), à la place de ZplGSCustom (origine non précisée).
#
# Lancé par scripts/build-zpl-fonts (fontTools épinglé, SOURCE_DATE_EPOCH fixe).
# Usage : python build.py SOURCE_VARIABLE.ttf DOSSIER_DE_SORTIE
import math
import sys

from fontTools import subset
from fontTools.fontBuilder import FontBuilder
from fontTools.pens.recordingPen import DecomposingRecordingPen
from fontTools.pens.transformPen import TransformPen
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.ttLib import TTFont
from fontTools.ttLib.removeOverlaps import removeOverlaps
from fontTools.varLib import instancer

COPYRIGHT = (
    "Copyright 2011 The Roboto Project Authors (https://github.com/googlefonts/roboto-classic). "
    "Modifications (graisse figée, sous-ensemble, recalage vertical, symboles GS) : contributeurs Printpit."
)
LICENSE_DESC = (
    "This Font Software is licensed under the SIL Open Font License, Version 1.1. "
    "This license is available with a FAQ at: https://openfontlicense.org"
)
LICENSE_URL = "https://openfontlicense.org"

# Métriques de la police d'origine (en fraction de l'em), reprises pour que les
# étiquettes gardent la même mise en page verticale : hauteur de capitale,
# ascendante, descendante, et ascendante/descendante Windows.
CAP_HEIGHT = 0.750
ASCENT = 0.750
DESCENT = -0.189
WIN_ASCENT = 0.991
WIN_DESCENT = 0.250

# Caractères conservés : Latin-1, Latin étendu A (polonais, turc, tchèque…),
# ponctuation typographique courante, €, ™, ligatures fi/fl.
UNICODES = (
    list(range(0x20, 0x7F))
    + list(range(0xA0, 0x180))
    + [0x192, 0x2C6, 0x2C7, 0x2D8, 0x2D9, 0x2DA, 0x2DB, 0x2DC, 0x2DD]
    + list(range(0x2013, 0x2015)) + list(range(0x2018, 0x2023)) + [0x2026, 0x2030, 0x2039, 0x203A]
    + [0x2044, 0x20AC, 0x2122, 0x2212, 0xFB01, 0xFB02]
)


def set_names(font, family, style, version):
    """Remplace la table name : nouveau nom (l'OFL interdit de garder un nom
    réservé ; Roboto n'en a pas, mais la police modifiée doit rester distincte)."""
    name = font["name"]
    name.names = []
    ps = (family + "-" + style).replace(" ", "")
    for nid, text in {
        0: COPYRIGHT,
        1: family,
        2: style,
        3: ps + ";" + version,
        4: family + " " + style,
        5: "Version " + version,
        6: ps,
        13: LICENSE_DESC,
        14: LICENSE_URL,
    }.items():
        name.setName(text, nid, 3, 1, 0x409)
        name.setName(text, nid, 1, 0, 0)


def set_vertical_metrics(font, upem):
    hhea, os2 = font["hhea"], font["OS/2"]
    hhea.ascent = os2.sTypoAscender = round(ASCENT * upem)
    hhea.descent = os2.sTypoDescender = round(DESCENT * upem)
    hhea.lineGap = os2.sTypoLineGap = 0
    os2.usWinAscent = round(WIN_ASCENT * upem)
    os2.usWinDescent = round(WIN_DESCENT * upem)


def transformed(glyph_set, name, matrix):
    """Contours du glyphe (composites décomposés) après transformation affine."""
    rec = DecomposingRecordingPen(glyph_set)
    glyph_set[name].draw(rec)
    pen = TTGlyphPen(None)
    rec.replay(TransformPen(pen, matrix))
    return pen.glyph()


def build_zpl0(src):
    font = TTFont(src)
    font = instancer.instantiateVariableFont(font, {"wght": 700})

    opts = subset.Options()
    opts.hinting = False
    opts.layout_features = []
    opts.drop_tables += ["GSUB", "GPOS", "GDEF", "STAT", "DSIG", "meta", "kern"]
    opts.name_IDs = ["*"]
    opts.notdef_outline = True
    sub = subset.Subsetter(opts)
    sub.populate(unicodes=UNICODES)
    sub.subset(font)
    # Les polices variables gardent des contours qui se chevauchent ; le
    # rastériseur de golang/freetype les évide (encoches blanches) : fusion.
    removeOverlaps(font)

    upem = font["head"].unitsPerEm
    glyf = font["glyf"]
    cmap = font.getBestCmap()
    h = glyf[cmap[ord("H")]]
    h.recalcBounds(glyf)
    sy = CAP_HEIGHT * upem / h.yMax

    # Recalage vertical : capitales à la hauteur de la police d'origine ; les
    # chasses (largeurs) sont gardées, déjà très proches (0,505 contre 0,507 em).
    glyph_set = font.getGlyphSet()
    new = {n: transformed(glyph_set, n, (1, 0, 0, sy, 0, 0)) for n in font.getGlyphOrder()}
    for n, g in new.items():
        glyf[n] = g
    os2 = font["OS/2"]
    os2.sCapHeight = round(os2.sCapHeight * sy)
    os2.sxHeight = round(os2.sxHeight * sy)
    set_vertical_metrics(font, upem)
    set_names(font, "Printpit ZPL0", "Bold", "1.000")
    return font


def circle(pen, cx, cy, r, clockwise):
    """Cercle en 8 arcs quadratiques (contour sans point sur la courbe)."""
    k = r / math.cos(math.pi / 8)
    pts = []
    for i in range(8):
        a = math.pi / 8 + i * math.pi / 4
        pts.append((round(cx + k * math.cos(a)), round(cy + k * math.sin(a))))
    if clockwise:
        pts.reverse()
    pen.qCurveTo(*pts, None)
    pen.closePath()


def ring(pen, cx, cy, r, stroke):
    circle(pen, cx, cy, r, True)  # contour extérieur : sens horaire (TrueType)
    circle(pen, cx, cy, r - stroke, False)


def draw_text(pen, base, text, cx, cy, cap):
    """Trace le texte de la police base, centré sur (cx, cy), capitales de hauteur cap."""
    gs = base.getGlyphSet()
    cmap = base.getBestCmap()
    upem = base["head"].unitsPerEm
    s = cap / (CAP_HEIGHT * upem)
    width = sum(base["hmtx"][cmap[ord(c)]][0] for c in text) * s
    x = cx - width / 2
    y = cy - cap / 2
    for c in text:
        name = cmap[ord(c)]
        rec = DecomposingRecordingPen(gs)
        gs[name].draw(rec)
        rec.replay(TransformPen(pen, (s, 0, 0, s, x, y)))
        x += base["hmtx"][name][0] * s


def build_gs(base):
    """Police GS : A ®, B ©, C ™, D marque UL, E marque CSA. Gabarits (chasse,
    boîte) repris de la police d'origine, exprimés ici pour un em de 900."""
    upem = base["head"].unitsPerEm
    k = upem / 900

    def mark(text, adv, cx, cy, r, stroke, cap):
        pen = TTGlyphPen(None)
        ring(pen, cx * k, cy * k, r * k, stroke * k)
        draw_text(pen, base, text, cx * k, cy * k, cap * k)
        return pen.glyph(), round(adv * k)

    glyphs, metrics = {}, {}
    empty = TTGlyphPen(None).glyph()
    notdef = TTGlyphPen(None)
    notdef.moveTo((round(40 * k), 0))
    notdef.lineTo((round(40 * k), round(700 * k)))
    notdef.lineTo((round(460 * k), round(700 * k)))
    notdef.lineTo((round(460 * k), 0))
    notdef.closePath()
    glyphs[".notdef"], metrics[".notdef"] = notdef.glyph(), round(500 * k)
    glyphs["space"], metrics["space"] = empty, round(1007 * k)

    glyphs["A"], metrics["A"] = mark("R", 646, 323, 495, 283, 50, 290)
    glyphs["B"], metrics["B"] = mark("C", 646, 323, 495, 283, 50, 290)

    tm = TTGlyphPen(None)
    draw_text(tm, base, "TM", 409 * k, 570 * k, 378 * k)
    glyphs["C"], metrics["C"] = tm.glyph(), round(818 * k)

    glyphs["D"], metrics["D"] = mark("UL", 1033, 516, 360, 453, 70, 380)
    glyphs["E"], metrics["E"] = mark("CSA", 1033, 516, 360, 453, 70, 300)

    order = [".notdef", "space", "A", "B", "C", "D", "E"]
    fb = FontBuilder(upem, isTTF=True)
    fb.setupGlyphOrder(order)
    fb.setupCharacterMap({0x20: "space", 0x41: "A", 0x42: "B", 0x43: "C", 0x44: "D", 0x45: "E"})
    fb.setupGlyf(glyphs)
    fb.setupHorizontalMetrics({n: (metrics[n], 0) for n in order})
    asc, gap = round(721 * k), round(81 * k)
    fb.setupHorizontalHeader(ascent=asc, descent=0, lineGap=gap)
    fb.setupOS2(
        sTypoAscender=asc, sTypoDescender=0, sTypoLineGap=gap,
        usWinAscent=asc + gap, usWinDescent=round(100 * k),
        fsType=0, achVendID="NONE",
    )
    fb.setupPost()
    fb.setupNameTable({})
    font = fb.font
    # Approche gauche (lsb) = xMin réel de chaque glyphe.
    glyf, hmtx = font["glyf"], font["hmtx"]
    for n in order:
        g = glyf[n]
        g.recalcBounds(glyf)
        hmtx[n] = (metrics[n], getattr(g, "xMin", 0))
    set_names(font, "Printpit ZPLGS", "Regular", "1.000")
    return font


def main():
    src, out = sys.argv[1], sys.argv[2]
    zpl0 = build_zpl0(src)
    zpl0.save(out + "/PrintpitZPL0-Bold.ttf")
    # Relecture de la police enregistrée : les glyphes GS en dérivent.
    base = TTFont(out + "/PrintpitZPL0-Bold.ttf")
    build_gs(base).save(out + "/PrintpitZPLGS.ttf")


if __name__ == "__main__":
    main()
