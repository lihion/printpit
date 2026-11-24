# syntax=docker/dockerfile:1

# Étape 1 : construction de l'IHM Svelte. Comme scripts/build-web : tests
# unitaires (node --test) puis « npm run build », qui précompresse les assets
# texte (web/scripts/compress.mjs : seul le .gz des fichiers ≥ 1 Kio est gardé).
FROM node:lts-alpine AS web
WORKDIR /w
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm test && npm run build

# Étape 2 : compilation du binaire statique.
FROM golang:1-alpine AS build
RUN apk add --no-cache libcap
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# L'IHM construite remplace la page de secours versionnée.
RUN rm -rf internal/webui/dist
COPY --from=web /w/dist internal/webui/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/printpit ./cmd/printpit \
    # Permet à l'utilisateur non-root d'écouter sur un port < 1024.
    && setcap cap_net_bind_service=+ep /out/printpit \
    && mkdir -p /out/data \
    && chown 65532:65532 /out/data

# Étape 3 : image finale minimale (variante « latest »).
FROM scratch AS latest
COPY --from=build /out/printpit /printpit
COPY --from=build --chown=65532:65532 /out/data /data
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
