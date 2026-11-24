# syntax=docker/dockerfile:1

# Version d'Alpine commune à la compilation de ghostpdl et à l'image full
# (mêmes bibliothèques C à la compilation et à l'exécution).
ARG ALPINE_VERSION=3.24

# Étape 1 : construction de l'IHM Svelte. Comme scripts/build-web : tests
# unitaires (node --test) puis « npm run build », qui précompresse les assets
# texte (web/scripts/compress.mjs : seul le .gz des fichiers ≥ 1 Kio est gardé).
# Exécutée sur la plate-forme de la machine de build (l'IHM ne dépend pas de
# l'architecture cible : pas d'émulation QEMU pour un build multi-arch).
FROM --platform=$BUILDPLATFORM node:lts-alpine AS web
WORKDIR /w
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm test && npm run build

# Étape 2 : compilation du binaire statique. Compilation croisée native
# (GOOS/GOARCH de la cible) sur la plate-forme de build, sans émulation.
FROM --platform=$BUILDPLATFORM golang:1-alpine AS build
RUN apk add --no-cache libcap
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# L'IHM construite remplace la page de secours versionnée.
RUN rm -rf internal/webui/dist
COPY --from=web /w/dist internal/webui/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/printpit ./cmd/printpit \
    # Permet à l'utilisateur non-root d'écouter sur un port < 1024.
    && setcap cap_net_bind_service=+ep /out/printpit \
    && mkdir -p /out/data \
    && chown 65532:65532 /out/data

# Binaire de test du paquet internal/render/ghost, exécuté dans l'étape
# full-test (mêmes gs/gpcl6 que l'image full) par scripts/test-full.
FROM build AS ghost-test-bin
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go test -c -trimpath -o /out/ghost.test ./internal/render/ghost

# Étape 3 : compilation de Ghostscript (gs) et GhostPCL (gpcl6), absents des
# paquets Alpine, depuis l'archive officielle ghostpdl (AGPL-3.0-or-later).
# Somme : fichier SHA512SUMS publié avec la release (sha256 de l'archive,
# affichée par GitHub : 605821a16ddbc159d8f6ccd961e0b96e6fee5af28048ea3b3ceaa1927237bdd6).
FROM alpine:${ALPINE_VERSION} AS ghostpdl
# Reprises dans l'étape : identifiant du cache et clé de l'arbre de compilation.
ARG ALPINE_VERSION
ARG TARGETARCH
ARG GHOSTPDL_VERSION=10.08.0
ARG GHOSTPDL_TAG=gs10080
ARG GHOSTPDL_SHA512=871bf662c4086c54735f0474ebacaf5a25191a197c7f7a6111f99fc4093d7c8beea38936dadff382d9213dc02d9e6dc3316f6453bd6687abe965af092424028b
# Pas de build-base : ses fortify-headers (#undef sprintf) cassent mkromfs,
# qui interdit sprintf par macro (erreur DO_NOT_USE_SPRINTF).
ARG GHOSTPDL_BUILD_PACKAGES="gcc musl-dev make binutils"
RUN apk add --no-cache ${GHOSTPDL_BUILD_PACKAGES}
# Bibliothèques tierces : copies fournies dans l'archive (zlib, libpng, jpeg,
# freetype, lcms2mt, openjpeg, jbig2dec, brotli) liées statiquement (leurs avis
# de licence sont copiés dans /opt/ghostpdl/share/licenses), d'où aucune
# dépendance d'exécution hors musl. Ressources PostScript, polices URW et
# polices PCL compilées dans les binaires (%rom%, compile-inits par défaut).
# Seuls les pilotes PNG (et pdfwrite, qui apporte le filtre RC4 dont
# l'interpréteur PDF a besoin à l'édition de liens) sont construits ; X11, CUPS, GTK, D-Bus, fontconfig,
# IJS, libpaper, libidn, Tesseract (OCR), TIFF et URF sont désactivés.
ARG GHOSTPDL_CONFIGURE="--without-x --disable-cups --disable-gtk --disable-dbus --disable-fontconfig --disable-contrib --without-ijs --without-libidn --without-libpaper --without-pdftoraster --without-tesseract --without-libtiff --without-urf --without-so --with-drivers=PNG,pdfwrite"
# Cache BuildKit : l'archive et l'arbre de compilation (un par version, chaîne
# de compilation et options) survivent à l'invalidation de la couche ; make ne
# recompile alors que le nécessaire. Un cache par architecture cible (un arbre
# amd64 ne doit jamais servir à arm64 lors d'un build multi-arch), verrouillé
# (sharing=locked) : deux builds simultanés ne compilent pas dans le même arbre.
# Alpine et l'architecture font aussi partie de la clé de l'arbre.
RUN --mount=type=cache,target=/cache,id=printpit-ghostpdl-${TARGETARCH},sharing=locked \
    set -eu; \
    archive="/cache/ghostpdl-${GHOSTPDL_VERSION}.tar.gz"; \
    if ! echo "${GHOSTPDL_SHA512}  ${archive}" | sha512sum -c -s 2>/dev/null; then \
      rm -f "${archive}"; \
      wget -q -O "${archive}" "https://github.com/ArtifexSoftware/ghostpdl-downloads/releases/download/${GHOSTPDL_TAG}/ghostpdl-${GHOSTPDL_VERSION}.tar.gz"; \
    fi; \
    echo "${GHOSTPDL_SHA512}  ${archive}" | sha512sum -c; \
    key=$(echo "${ALPINE_VERSION} ${TARGETARCH} ${GHOSTPDL_VERSION} ${GHOSTPDL_BUILD_PACKAGES} ${GHOSTPDL_CONFIGURE}" | sha1sum | cut -c1-12); \
    src="/cache/src-${GHOSTPDL_VERSION}-${key}"; \
    if [ ! -f "${src}/.configured" ]; then \
      rm -rf "${src}" && mkdir -p "${src}"; \
      tar -xzf "${archive}" -C "${src}" --strip-components=1; \
      cd "${src}" && ./configure ${GHOSTPDL_CONFIGURE} && touch .configured; \
    fi; \
    cd "${src}" && make -j"$(nproc)" gs gpcl6; \
    mkdir -p /opt/ghostpdl/bin; \
    install -m 0755 bin/gs bin/gpcl6 /opt/ghostpdl/bin/; \
    strip /opt/ghostpdl/bin/gs /opt/ghostpdl/bin/gpcl6; \
    lic=/opt/ghostpdl/share/licenses; \
    mkdir -p "${lic}"; \
    cp LICENSE "${lic}/ghostpdl.LICENSE"; \
    cp doc/COPYING "${lic}/AGPL-3.0.COPYING"; \
    cp pcl/LICENSE "${lic}/ghostpcl.LICENSE"; \
    cp freetype/LICENSE.TXT "${lic}/freetype.LICENSE.TXT"; \
    cp freetype/docs/FTL.TXT "${lic}/freetype.FTL.TXT"; \
    cp jpeg/README "${lic}/libjpeg-ijg.README"; \
    cp libpng/LICENSE "${lic}/libpng.LICENSE"; \
    cp zlib/LICENSE "${lic}/zlib.LICENSE"; \
    cp lcms2mt/COPYING "${lic}/lcms2.COPYING"; \
    cp openjpeg/LICENSE "${lic}/openjpeg.LICENSE"; \
    cp jbig2dec/LICENSE "${lic}/jbig2dec.LICENSE"; \
    cp brotli/LICENSE "${lic}/brotli.LICENSE"; \
    cp DroidSansFallback.NOTICE "${lic}/droid-sans-fallback.NOTICE"; \
    grep '^%%Copyright:' Resource/CMap/H | sed 's/^%%Copyright: \{0,1\}//' >"${lic}/adobe-cmap.NOTICE"

# Étape 4 : image « full » (Alpine + Ghostscript + GhostPCL) : rendus PS,
# PCL et PDF côté serveur. Construite par « docker build --target full ».
FROM alpine:${ALPINE_VERSION} AS full
ARG GHOSTPDL_VERSION=10.08.0
ARG GHOSTPDL_TAG=gs10080
COPY --from=ghostpdl /opt/ghostpdl /opt/ghostpdl
COPY --from=build /out/printpit /printpit
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE THIRD_PARTY.md /licenses/
# Textes complets des modules Go et paquets npm embarqués (scripts/check-licenses).
COPY licenses/ /licenses/
USER 65532:65532
ENV PATH=/opt/ghostpdl/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    PRINTPIT_DATA=/data
VOLUME /data
EXPOSE 8631 9100 631 515 161/udp
HEALTHCHECK CMD ["/printpit", "healthcheck"]
ENTRYPOINT ["/printpit"]
LABEL org.opencontainers.image.title="printpit" \
      org.opencontainers.image.description="Imprimantes virtuelles pour capturer et inspecter des travaux d'impression (avec Ghostscript et GhostPCL)" \
      org.opencontainers.image.licenses="MIT AND AGPL-3.0-or-later" \
      org.opencontainers.image.source="https://github.com/printpit/printpit" \
      io.printpit.ghostpdl.version="${GHOSTPDL_VERSION}" \
      io.printpit.ghostpdl.source="https://github.com/ArtifexSoftware/ghostpdl-downloads/releases/download/${GHOSTPDL_TAG}/ghostpdl-${GHOSTPDL_VERSION}.tar.gz"

# Étape de test : l'image full et le binaire de test du paquet ghost.
FROM full AS full-test
COPY --from=ghost-test-bin /out/ghost.test /ghost.test
ENTRYPOINT ["/ghost.test"]

# Étape 5 : image finale minimale (variante « latest », cible par défaut :
# dernière étape du fichier).
FROM scratch AS latest
COPY --from=build /out/printpit /printpit
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE THIRD_PARTY.md /licenses/
# Textes complets des modules Go et paquets npm embarqués (scripts/check-licenses).
COPY licenses/ /licenses/
USER 65532:65532
ENV PRINTPIT_DATA=/data
VOLUME /data
EXPOSE 8631 9100 631 515 161/udp
HEALTHCHECK CMD ["/printpit", "healthcheck"]
ENTRYPOINT ["/printpit"]
LABEL org.opencontainers.image.title="printpit" \
      org.opencontainers.image.description="Imprimantes virtuelles pour capturer et inspecter des travaux d'impression" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.source="https://github.com/printpit/printpit"
