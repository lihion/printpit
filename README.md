# Printpit

[![CI](https://github.com/printpit/printpit/actions/workflows/ci.yml/badge.svg)](https://github.com/printpit/printpit/actions/workflows/ci.yml)

Printpit est une imprimante virtuelle qui capture les travaux d'impression, à la manière de
[Mailpit](https://mailpit.axllent.org/) pour les e-mails. Votre application imprime vers Printpit
comme vers une vraie imprimante ; vous inspectez ensuite les travaux reçus (langage détecté,
taille, contenu brut, aperçu des pages) dans une interface web ou via une API REST, sans papier ni
matériel. Idéal pour développer et tester des applications qui impriment des étiquettes, des
tickets de caisse ou des documents, en local comme en intégration continue.

Fonctionnalités :

- imprimantes virtuelles sur le port RAW (JetDirect, TCP 9100 et suivants), en IPP/IPPS (port 631,
  conforme IPP Everywhere) et en LPD (port 515) ;
- découverte automatique sur le réseau local (mDNS / DNS-SD, AirPrint, Mopria) : les postes Windows,
  macOS, Linux, iOS et Android voient les imprimantes sans configuration ;
- agent SNMP en lecture seule (port 161/UDP) pour les outils de supervision et les assistants d'ajout ;
- détection du langage reçu : PDF, PostScript, PCL, PWG Raster, URF, ZPL, EPL, ESC/POS, texte (sinon binaire) ;
- aperçus des pages : PDF, PWG Raster, URF, étiquettes ZPL et EPL, tickets ESC/POS (et PostScript,
  PCL avec l'image `full`) ;
- interface web temps réel et API REST : attente d'un travail dans un test, simulation de pannes
  (hors ligne, plus de papier, lenteur, refus…) ;
- imprimantes déclarées dans l'interface, dans un fichier YAML ou par l'API, à partir de modèles
  prédéfinis (bureautique A4, Zebra, Epson TM-T88…) ;
- image Docker minimale (binaire statique, base `scratch`, moins de 25 Mio) et image `full`
  (Ghostscript et GhostPCL) qui rend aussi PostScript, PCL et PDF côté serveur (voir [Images](#images)).

## Sommaire

- [Démarrage rapide](#démarrage-rapide)
- [Imprimer vers Printpit](#imprimer-vers-printpit)
- [Déclarer des imprimantes](#déclarer-des-imprimantes)
- [Simuler une panne](#simuler-une-panne)
- [Consulter les travaux (et les attendre dans un test)](#consulter-les-travaux-et-les-attendre-dans-un-test)
- [Aperçus (rendu côté serveur)](#aperçus-rendu-côté-serveur)
- [Référence de l'API](#référence-de-lapi)
- [Exemples d'intégration : curl, PHP, Python, React](#exemples-dintégration)
- [Configuration](#configuration) · [Ports](#ports) · [Protocoles réseau](#protocoles-réseau) ·
  [Découverte](#découverte-mdns--dns-sd) · [Sécurité](#sécurité)
- [Joindre Printpit depuis une autre stack Docker](#joindre-printpit-depuis-une-autre-stack-docker)
- [Images](#images) · [Publication](#publication-docker-hub) · [Contribution](#contribution) ·
  [Licence](#licence)

## Démarrage rapide

```sh
git clone https://github.com/printpit/printpit.git && cd printpit
docker compose up -d --build
```

L'interface est disponible sur <http://localhost:8631>. Le `compose.yaml` fourni déclare trois
imprimantes (voir `printpit.example.yaml`) :

| Imprimante | Slug | Accès |
| --- | --- | --- |
| Zebra 4×6 (étiquettes ZPL, 203 dpi) | `zebra-4x6` | RAW, port 9100 |
| Epson TM-T88 80 mm (tickets ESC/POS) | `ticket-80` | RAW, port 9101 |
| « Bureau A4 » (bureautique couleur recto-verso) | `bureau` | IPP/IPPS (631), LPD (515), RAW (9102) |

Les postes du réseau local découvrent « Bureau A4 » d'eux-mêmes (voir [Découverte](#découverte-mdns--dns-sd)
et la recette pas à pas dans [`docs/recette.md`](docs/recette.md)).

Envoyer une étiquette de test :

```sh
printf '^XA^FO50,50^ADN,36,20^FDBonjour^FS^XZ' | nc -q1 localhost 9100
```

Le travail apparaît aussitôt dans l'interface, et sur <http://localhost:8631/api/v1/jobs>.

## Imprimer vers Printpit

Votre application imprime vers Printpit exactement comme vers le matériel réel : seule l'adresse
change (par variable d'environnement ou fichier de configuration de l'application).

| Protocole | Adresse | Exemple |
| --- | --- | --- |
| RAW / JetDirect | `<hôte>:<port de l'imprimante>` | `nc -q1 <hôte> 9100 < etiquette.zpl` |
| IPP | `ipp://<hôte>:631/ipp/print/<slug>` | `ipptool -tf doc.pdf ipp://<hôte>:631/ipp/print/bureau print-job.test`, ou ajout d'une imprimante IPP Everywhere sur le poste |
| IPPS | `ipps://<hôte>:631/ipp/print/<slug>` | même chemin, en TLS (certificat auto-signé par défaut) |
| LPD | file `<slug>` sur `<hôte>:515` | `lpr -H <hôte> -P bureau doc.pdf` |

En RAW, un travail correspond à une connexion : il se termine à la fermeture du socket (ou après
`PRINTPIT_RAW_IDLE_TIMEOUT` d'inactivité). Les requêtes d'état des pilotes (`~HS` en ZPL,
`DLE EOT` en ESC/POS) reçoivent une réponse réaliste.

## Déclarer des imprimantes

### Dans l'interface

Bouton d'ajout d'imprimante : choisir un modèle prédéfini (Bureautique A4, Zebra ZD421 203 dpi,
Zebra 300 dpi 100×150, Epson TM-T88 80 mm, Ticket 57 mm) puis ajuster les champs.

### Par fichier YAML

Pointer `PRINTPIT_CONFIG` vers un fichier (voir `printpit.example.yaml`). Chaque entrée peut partir
d'un modèle (`preset`) et surcharger n'importe quel champ ; `slug` est obligatoire. Les imprimantes
issues du fichier sont rechargées à chaque démarrage.

```yaml
printers:
  - slug: zebra-4x6
    preset: zebra-zd421-203
    raw: {enabled: true, port: 9100}
  - slug: ticket-80
    preset: epson-tm-t88
    raw: {enabled: true, port: 9101}
```

### Par l'API

Les requêtes `POST` et `PUT` doivent porter `Content-Type: application/json` (sinon réponse 415,
`{"error":"unsupported_media_type"}`).

```sh
# Liste des modèles prédéfinis
curl -s http://localhost:8631/api/v1/presets

# Créer une imprimante à partir d'un modèle, en surchargeant le port
curl -s -X POST http://localhost:8631/api/v1/printers \
  -H 'Content-Type: application/json' \
  -d '{"preset":"receipt-57","slug":"caisse","raw":{"enabled":true,"port":9102}}'

# Lister / supprimer
curl -s http://localhost:8631/api/v1/printers
curl -s -X DELETE http://localhost:8631/api/v1/printers/caisse
```

## Simuler une panne

Types : `offline`, `slow`, `media-empty`, `door-open`, `paused`, `reject`, `http-500`.
`once` limite la panne à un seul travail ; il est refusé (réponse 400) pour `media-empty`,
`door-open` et `paused`, dont l'effet dure tant que la panne est active.

Comportement de chaque panne sur le port RAW :

| Panne | Effet en RAW |
| --- | --- |
| `offline` | Connexion refusée (listener fermé) ; avec `once`, la prochaine connexion est coupée par un RST puis la panne disparaît |
| `slow` | Retard (`delayMs`) à l'acceptation de la connexion ; avec `once`, seulement pour le prochain vrai travail (une connexion d'état seule ne la consomme pas) |
| `media-empty`, `door-open`, `paused` | Le travail est reçu mais retenu (statut `held`) ; il est libéré à la levée de la panne ou à son remplacement par une panne qui ne retient pas. L'état est reflété dans les réponses `~HS` / `~HQES` (ZPL) et `DLE EOT` / ASB (ESC/POS) |
| `reject` | Le travail est enregistré avec le statut `rejected` et la raison de la panne |
| `http-500` | Sans objet en RAW (en IPP : réponse HTTP 500 sans corps IPP) : ignorée, ni effet ni consommation |

Les requêtes d'état en tête de connexion (`~HS`, `DLE EOT`, `GS a`) reçoivent une réponse mais ne
sont pas conservées dans les données brutes du travail.

En IPP / IPPS, la panne s'applique aux soumissions (Print-Job, et Send-Document / Close-Job d'un
travail créé) ; les interrogations (Get-Printer-Attributes, Get-Jobs, Get-Job-Attributes, Validate-Job)
ne la consomment jamais :

| Panne | Effet en IPP |
| --- | --- |
| `offline` | `printer-state` arrêté (`offline-report`), `printer-is-accepting-jobs` faux ; une soumission voit sa connexion fermée (RST) après lecture de la requête, sans réponse. Avec `once`, la panne n'est consommée qu'au premier vrai travail |
| `slow` | Retard (`delayMs`) avant de traiter la soumission |
| `media-empty`, `door-open`, `paused` | Travail reçu et retenu (`held`, `job-state` `pending-held`) ; `printer-state-reasons` reflète la panne (`media-empty-error`, `door-open-error`, `paused`) |
| `reject` | Travail enregistré `rejected` ; la réponse porte le statut `ippStatus` de la panne (`server-error-busy` par défaut) |
| `http-500` | Réponse HTTP 500 sans corps IPP |

En LPD, la panne est consommée à la réception d'un travail (commande `02`), sauf `offline` « once »,
consommée par la première connexion quelle que soit sa commande :

| Panne | Effet en LPD |
| --- | --- |
| `offline` | Connexion coupée par un RST dès la première commande ; l'état de file l'annonce `offline` |
| `slow` | Acquittement (ACK) de la commande de réception retardé de `delayMs` |
| `media-empty`, `door-open`, `paused` | Travail reçu, acquitté et retenu (`held`) ; listé dans l'état de file |
| `reject` | Travail enregistré `rejected` ; le fichier reçoit un refus (NAK) |
| `http-500` | Sans objet en LPD : ignorée, ni effet ni consommation |

**Limite** : un travail correspond à une connexion. Un client qui garde le socket ouvert et sonde
plus souvent que `PRINTPIT_RAW_IDLE_TIMEOUT` voit son étiquette enregistrée seulement à la
fermeture de la connexion.

```sh
# Imprimante hors ligne
curl -s -X PUT http://localhost:8631/api/v1/printers/zebra-4x6/fault \
  -H 'Content-Type: application/json' \
  -d '{"type":"offline","once":false}'

# Réponse lente (2 s)
curl -s -X PUT http://localhost:8631/api/v1/printers/zebra-4x6/fault \
  -H 'Content-Type: application/json' \
  -d '{"type":"slow","delayMs":2000,"once":false}'

# Retour à la normale
curl -s -X DELETE http://localhost:8631/api/v1/printers/zebra-4x6/fault
```

## Consulter les travaux (et les attendre dans un test)

```sh
curl -s http://localhost:8631/api/v1/jobs                    # liste
curl -s http://localhost:8631/api/v1/jobs/<id>               # détail
curl -s http://localhost:8631/api/v1/jobs/<id>/raw -o job.bin # données brutes
curl -s -X DELETE http://localhost:8631/api/v1/jobs          # tout effacer
```

`jobs/wait` bloque jusqu'à l'arrivée d'un nouveau travail (code 408 en cas de délai dépassé),
pratique dans des tests automatisés. Filtres : `printer`, `language`, `status` ; `timeout`
(ex. `30s`) et `since` (horodatage RFC 3339).

Par défaut `since` vaut « maintenant » : un travail arrivé avant l'appel n'est pas vu. Pour ne rien
manquer, notez l'instant t0 **avant** d'envoyer l'impression, puis passez `since=t0` :

```sh
t0=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
printf '^XA^FDtest^FS^XZ' | nc -q1 <hôte> 9100
curl -s "http://localhost:8631/api/v1/jobs/wait?printer=zebra-4x6&language=zpl&timeout=30s&since=$t0"
```

Le flux temps réel (SSE) est sur `/api/v1/events`, l'état de santé sur `/api/v1/health`.

## Aperçus (rendu côté serveur)

Après la capture, Printpit rend en arrière-plan un aperçu PNG par page (ou par étiquette) des
langages qu'il sait dessiner dans la variante de l'image (voir [Images](#images)). Le rendu ne
touche jamais au brut : un échec de rendu n'empêche ni de consulter ni de télécharger le travail.

`GET /api/v1/jobs/{id}` expose trois champs :

| Champ | Valeurs | Sens |
| --- | --- | --- |
| `renderable` | `true` / `false` | un rendu serveur existe pour ce langage dans cette variante |
| `renderStatus` | `none`, `pending`, `done`, `failed` | état du rendu (`none` : aucun rendu prévu) |
| `renderError` | texte | cause de l'échec (`failed`) ou avertissement d'un rendu réussi (`done`) |

`GET /api/v1/jobs/{id}/render/{page}` (page ≥ 1) renvoie l'aperçu :

| Réponse | Cas |
| --- | --- |
| `200 image/png` | page rendue |
| `404` | travail inconnu ou page hors plage |
| `409 {"error":"render_pending"}` | rendu en file ou en cours : réessayer plus tard |
| `409 {"error":"render_unavailable","variant":"latest"}` | aucun rendu serveur pour ce langage dans cette variante |
| `422 {"error":"render_failed","message":"…"}` | rendu échoué (le brut reste disponible) |

Dans un test automatisé, attendre `renderStatus` différent de `pending` avant de lire les pages
(`done` : pages disponibles ; `failed` : lire `renderError`) :

```sh
until [ "$(curl -s http://localhost:8631/api/v1/jobs/$id | jq -r .renderStatus)" != pending ]; do sleep 0.2; done
curl -s http://localhost:8631/api/v1/jobs/$id/render/1 -o page-1.png
```

Le brut (`/raw`) et les aperçus (`/render`) sont servis avec `X-Content-Type-Options: nosniff` et
`Content-Security-Policy: sandbox` : ouverts directement dans le navigateur, ils sont isolés de
l'interface.

Limites connues :

- `PRINTPIT_RENDER_DPI` ne s'applique qu'aux rasters PWG/URF (un raster plus fin est réduit) et aux
  rendus Ghostscript/GhostPCL ; les étiquettes (ZPL, EPL) et les tickets (ESC/POS) sont dessinés à
  la résolution du profil de l'imprimante.
- Un rendu limité par `PRINTPIT_RENDER_MAX_PAGES` garde les N premières pages, reste `done` et
  l'indique dans `renderError` (« Rendu limité aux N premières pages », suivi le cas échéant de
  l'avertissement du moteur). Pour PDF et ZPL, `pages` reste le compte du document ; pour les
  rasters PWG/URF, ESC/POS, PostScript et PCL, dont le nombre de pages n'est connu qu'au rendu,
  `pages` vaut alors N et sous-estime le document.
- Les travaux capturés avant l'arrivée des aperçus ont `renderStatus` `none` : leur rendu répond
  `409 render_unavailable`.
- Un document ZPL de plus de 1 Mio est analysé par blocs d'environ 1 Mio coupés après un `^XZ`
  littéral : un changement de caractère de commande (`^CC`, `^CT`) est perdu au-delà du premier
  bloc, et les étiquettes suivantes peuvent être mal rendues.
- Le texte EPL et ESC/POS est dessiné avec la police Go Mono, et la police ZPL « 0 » avec une
  dérivée libre de Roboto Condensed : des approximations des polices résidentes des imprimantes,
  pas une reproduction exacte.
- Dans l'image `full`, un PDF dont le rendu Ghostscript échoue peut encore être affiché par pdf.js
  dans l'interface (bouton « Afficher avec le navigateur »).

## Référence de l'API

Base : `http://<hôte>:8631/api/v1`. Réponses en JSON (UTF-8), sauf `/raw`, `/render` et `/events`.

### Conventions

- **Corps des requêtes** : `POST` et `PUT` exigent `Content-Type: application/json` (sinon `415`) ;
  cette règle protège l'API contre les requêtes intersites (CSRF).
- **Authentification** : si `PRINTPIT_UI_AUTH` est défini, toute requête (sauf `/api/v1/health`)
  porte une authentification HTTP Basic (`curl -u utilisateur:motdepasse …`) ; sinon `401`.
- **CORS** : l'API n'envoie pas d'en-têtes CORS. Une application web servie depuis une autre origine
  passe par un relais (proxy) de même origine : voir l'[exemple React](#react).
- **Dates** : RFC 3339 en UTC (`2026-11-24T07:43:23.943Z`) ; les fractions de seconde sont acceptées.
- **Erreurs** : corps `{"error": "<code>", "message": "<détail en français>"}` :

| HTTP | `error` | Cas |
| --- | --- | --- |
| 400 | `bad_request` | paramètre ou corps JSON invalide |
| 400 | `validation` | imprimante incohérente (tous les problèmes listés dans `message`) |
| 401 | `unauthorized` | authentification absente ou incorrecte |
| 404 | `not_found` | imprimante, travail, page ou route inconnus |
| 408 | `timeout` | `jobs/wait` : aucun travail dans le délai |
| 409 | `conflict` | slug ou port RAW déjà utilisé |
| 409 | `read_only` | imprimante déclarée dans le fichier YAML (seules les pannes sont pilotables) |
| 409 | `render_pending`, `render_unavailable` | aperçu pas encore prêt, ou impossible dans cette variante |
| 415 | `unsupported_media_type` | `POST` / `PUT` sans `Content-Type: application/json` |
| 422 | `render_failed` | rendu de l'aperçu échoué |
| 500 | `internal` | erreur interne (voir les logs) |

### Points d'entrée

| Méthode et chemin | Rôle | Réponse |
| --- | --- | --- |
| `GET /health` | état de santé, sans authentification | `{"status":"ok","variant":"latest"}` |
| `GET /services` | état des services réseau (IPP, LPD, SNMP, mDNS) | voir [Protocoles réseau](#protocoles-réseau) |
| `GET /presets` | modèles d'imprimantes prédéfinis | `[{"id","label","printer"}]` |
| `GET /printers` | imprimantes, triées par slug | `[Printer]` |
| `POST /printers` | créer (champs de `Printer`, plus `preset` optionnel) | `201 Printer` |
| `GET /printers/{slug}` | détail | `Printer` |
| `PUT /printers/{slug}` | remplacer (document complet, ex. obtenu par `GET`) | `Printer` |
| `DELETE /printers/{slug}` | supprimer | `204` |
| `PUT /printers/{slug}/fault` | simuler une panne (`Fault`) | `Printer` |
| `DELETE /printers/{slug}/fault` | lever la panne | `Printer` |
| `GET /jobs` | liste filtrée et paginée, du plus récent au plus ancien | `{"total": n, "jobs": [Job]}` |
| `DELETE /jobs` | effacer tous les travaux | `204` |
| `GET /jobs/wait` | attendre le prochain travail | `Job`, ou `408` |
| `GET /jobs/{id}` | détail | `Job` |
| `DELETE /jobs/{id}` | supprimer | `204` |
| `GET /jobs/{id}/raw` | données brutes, en flux (`?download=1` : pièce jointe `<numéro>.<ext>`) | octets |
| `GET /jobs/{id}/render/{page}` | aperçu PNG de la page (≥ 1) | `image/png` (voir [Aperçus](#aperçus-rendu-côté-serveur)) |
| `GET /events` | flux temps réel (Server-Sent Events) | `text/event-stream` |

**Paramètres de `GET /jobs`** : `printer` (slug), `language`, `status`, `protocol` (`raw`, `ipp`,
`ipps`, `lpd`), `since` / `until` (date de réception), `limit` (défaut 50, maximum 500 ; `0` vaut
500), `offset`.

**Paramètres de `GET /jobs/wait`** : `printer`, `language`, `status` ; `timeout` (durée Go : `500ms`,
`30s`, `2m` ; défaut 30 s, plafonné à 120 s) ; `since` (défaut : l'instant de l'appel). La réponse
est le premier travail reçu après `since` qui correspond aux filtres, y compris s'il est arrivé
avant l'appel : notez `since` **avant** d'imprimer, comme dans les exemples ci-dessous. Si
l'application et Printpit tournent sur des machines différentes, leurs horloges doivent être
synchronisées (NTP).

### Objets

**Job** (travail capturé) :

| Champ | Type | Description |
| --- | --- | --- |
| `id` | texte | identifiant (ULID) |
| `number` | entier | numéro croissant (`job-id` IPP, numéro LPD, numéro affiché dans l'IHM) |
| `printer` | texte | slug de l'imprimante |
| `protocol` | texte | `raw`, `ipp`, `ipps` ou `lpd` |
| `client` | texte | adresse IP du poste émetteur |
| `language` | texte | langage détecté : `pdf`, `postscript`, `pcl`, `pwg-raster`, `urf`, `zpl`, `epl`, `escpos`, `text`, `binary` |
| `declaredFormat` | texte | format annoncé par le client (IPP `document-format`, LPD), s'il y en a un |
| `size` | entier | taille en octets |
| `truncated` | booléen | travail coupé à `PRINTPIT_MAX_JOB_SIZE` |
| `pages` | entier | pages ou étiquettes (`0` : inconnu) |
| `status` | texte | `completed`, `held` (retenu par une panne), `rejected` ou `canceled` |
| `reason` | texte | motif d'un refus ou d'une retenue |
| `attributes` | objet | attributs reçus (IPP : `job-name`, `copies`, `sides`, `media`… ; LPD : fichier de contrôle) |
| `renderable`, `renderStatus`, `renderError` | | état de l'aperçu (voir [Aperçus](#aperçus-rendu-côté-serveur)) |
| `receivedAt`, `completedAt` | date | réception, fin de réception |

**Printer** (imprimante virtuelle) :

| Champ | Type | Description |
| --- | --- | --- |
| `slug` | texte | identifiant (`[a-z0-9][a-z0-9-]{0,62}`), file LPD et chemin IPP |
| `name`, `make`, `model`, `location` | texte | nom affiché, fabricant et modèle annoncés (IPP, mDNS, SNMP), emplacement |
| `uuid` | texte | identifiant stable (annoncé en IPP et mDNS) |
| `origin` | texte | `ui` (IHM ou API, modifiable) ou `config` (fichier YAML, lecture seule) |
| `kind` | texte | `document`, `label` ou `receipt` |
| `raw` | objet | `{"enabled": bool, "port": 1024-65535}` |
| `ipp`, `lpd` | objet | `{"enabled": bool}` |
| `mdns` | booléen | annonce sur le réseau local |
| `languages` | liste | langages acceptés (voir `Job.language`) |
| `media`, `defaultMedia` | liste, texte | supports `{"name","widthMm","heightMm"}` (`heightMm` 0 : rouleau continu) et support par défaut |
| `resolutions` | liste | résolutions en dpi |
| `color`, `duplex` | booléen | couleur, recto-verso |
| `fault` | objet ou `null` | panne en cours (`Fault`) |
| `listener` | objet | lecture seule : état du port RAW `{"listening","addr","statusQueries"}` (ignoré en `PUT`) |

**Fault** (panne simulée) : `{"type": "offline" | "slow" | "media-empty" | "door-open" | "paused" | "reject" | "http-500", "once": bool, "delayMs": n, "ippStatus": "…"}`.
`delayMs` est requis pour `slow` ; `ippStatus` (statut IPP renvoyé par `reject`, défaut
`server-error-busy`) est optionnel. Effets détaillés : [Simuler une panne](#simuler-une-panne).

### Événements temps réel (`GET /events`)

Flux SSE (`event:` puis `data:` en JSON), avec un commentaire `: ping` périodique pour garder la
connexion ouverte. Un abonné trop lent peut perdre des événements : rechargez la liste après une
reconnexion.

| `event` | `data` |
| --- | --- |
| `job.created`, `job.updated` | `Job` complet (`job.updated` : changement de statut, fin de rendu…) |
| `job.deleted` | `id` du travail |
| `jobs.cleared` | `null` (tous les travaux effacés) |
| `printer.created`, `printer.updated` | `Printer` |
| `printer.deleted`, `printer.identified` | slug (`printer.identified` : opération IPP Identify-Printer reçue) |

```sh
curl -N http://localhost:8631/api/v1/events
# event: job.created
# data: {"id":"01M87E49WJ85AZTVYTP491MJD7","number":127,"printer":"zebra-4x6","protocol":"raw",…}
```

## Exemples d'intégration

Ces exemples s'appuient sur l'imprimante `zebra-4x6` du `compose.yaml` fourni (port RAW 9100) et
sur Printpit joignable en `localhost:8631`. Le principe est toujours le même :

1. noter l'instant `since` ;
2. faire imprimer le code testé (ici, un envoi direct sur le port RAW) ;
3. attendre le travail avec `GET /jobs/wait?since=…` ;
4. vérifier le travail : statut, langage, contenu brut, aperçu.

### curl

Test de bout en bout en shell (dépendances : `curl`, `jq`, `nc`) :

```sh
set -eu
API=http://localhost:8631/api/v1

# 1. Noter l'instant AVANT d'imprimer, pour ne pas rater le travail
t0=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)

# 2. Imprimer (ici une étiquette ZPL sur le port RAW de la Zebra)
printf '^XA^FO50,50^A0N,50,50^FDColis 42^FS^XZ' | nc -q1 localhost 9100

# 3. Attendre le travail (échec curl -f si 408 : aucun travail dans le délai)
job=$(curl -sf "$API/jobs/wait?printer=zebra-4x6&language=zpl&timeout=10s&since=$t0")
id=$(echo "$job" | jq -r .id)
echo "$job" | jq '{number, language, size, status}'

# 4. Vérifier le contenu brut
curl -sf "$API/jobs/$id/raw" | grep -q 'Colis 42'

# 5. Attendre la fin du rendu puis récupérer l'aperçu de la première étiquette
until [ "$(curl -sf "$API/jobs/$id" | jq -r .renderStatus)" != pending ]; do sleep 0.2; done
curl -sf "$API/jobs/$id/render/1" -o etiquette.png
```

Autres opérations courantes :

```sh
API=http://localhost:8631/api/v1

# Travaux ZPL de la Zebra reçus depuis une date, 20 par page
curl -s "$API/jobs?printer=zebra-4x6&language=zpl&since=2026-11-24T00:00:00Z&limit=20&offset=0" | jq '.total, .jobs[].number'

# Télécharger le brut sous son nom (ex. 127.zpl)
curl -sOJ "$API/jobs/<id>/raw?download=1"

# Modifier une imprimante créée par l'API ou l'IHM : GET, modification, PUT du document complet
curl -s "$API/printers/caisse" | jq '.location = "Comptoir"' \
  | curl -s -X PUT "$API/printers/caisse" -H 'Content-Type: application/json' -d @-

# Panne « plus de papier » : les travaux suivants sont reçus mais retenus (status « held »)
curl -s -X PUT "$API/printers/zebra-4x6/fault" -H 'Content-Type: application/json' -d '{"type":"media-empty","once":false}'
curl -s -X DELETE "$API/printers/zebra-4x6/fault"   # la levée libère les travaux retenus

# Avec authentification (PRINTPIT_UI_AUTH=admin:secret)
curl -s -u admin:secret "$API/jobs"

# Remise à zéro entre deux tests
curl -s -X DELETE "$API/jobs"
```

### PHP

Client sans dépendance (extension `curl`), à placer par exemple dans `tests/PrintpitClient.php` :

```php
<?php

declare(strict_types=1);

/**
 * Client minimal de l'API Printpit (extension curl, aucune dépendance).
 */
final class PrintpitClient
{
    public function __construct(
        private readonly string $baseUrl = 'http://localhost:8631',
        private readonly ?string $auth = null, // « utilisateur:motdepasse » si PRINTPIT_UI_AUTH est défini
    ) {
    }

    /**
     * Attend le prochain travail correspondant aux filtres (printer, language, status).
     * Renvoie null si aucun travail n'arrive dans le délai (réponse 408).
     */
    public function waitJob(array $filters = [], string $timeout = '30s', ?\DateTimeInterface $since = null): ?array
    {
        $query = $filters + ['timeout' => $timeout];
        if ($since !== null) {
            $query['since'] = \DateTimeImmutable::createFromInterface($since)
                ->setTimezone(new \DateTimeZone('UTC'))
                ->format('Y-m-d\TH:i:s.u\Z');
        }
        [$status, $body] = $this->request('GET', '/api/v1/jobs/wait?' . http_build_query($query));

        return $status === 408 ? null : $this->decode($status, $body);
    }

    /** Liste paginée : ['total' => int, 'jobs' => array]. */
    public function jobs(array $filters = []): array
    {
        return $this->decode(...$this->request('GET', '/api/v1/jobs?' . http_build_query($filters)));
    }

    public function job(string $id): array
    {
        return $this->decode(...$this->request('GET', '/api/v1/jobs/' . rawurlencode($id)));
    }

    /** Données brutes du travail, telles que reçues. */
    public function raw(string $id): string
    {
        [$status, $body] = $this->request('GET', '/api/v1/jobs/' . rawurlencode($id) . '/raw');
        $this->decode($status, $status === 200 ? 'null' : $body);

        return $body;
    }

    /** Aperçu PNG d'une page, une fois le rendu terminé (null : pas de rendu serveur). */
    public function renderPng(string $id, int $page = 1, float $timeoutSeconds = 30.0): ?string
    {
        $deadline = microtime(true) + $timeoutSeconds;
        do {
            $job = $this->job($id);
            if ($job['renderStatus'] === 'none') {
                return null;
            }
            if ($job['renderStatus'] === 'failed') {
                throw new \RuntimeException('Rendu échoué : ' . ($job['renderError'] ?? ''));
            }
            if ($job['renderStatus'] === 'done') {
                [$status, $body] = $this->request('GET', sprintf('/api/v1/jobs/%s/render/%d', rawurlencode($id), $page));
                $this->decode($status, $status === 200 ? 'null' : $body);

                return $body;
            }
            usleep(200_000);
        } while (microtime(true) < $deadline);

        throw new \RuntimeException('Rendu toujours en cours après ' . $timeoutSeconds . ' s');
    }

    /** Simule une panne : offline, slow, media-empty, door-open, paused, reject, http-500. */
    public function setFault(string $printer, string $type, bool $once = false, ?int $delayMs = null): array
    {
        $fault = [
            'type' => $type,
            'once' => $once,
        ];
        if ($delayMs !== null) {
            $fault['delayMs'] = $delayMs;
        }

        return $this->decode(...$this->request('PUT', '/api/v1/printers/' . rawurlencode($printer) . '/fault', $fault));
    }

    public function clearFault(string $printer): array
    {
        return $this->decode(...$this->request('DELETE', '/api/v1/printers/' . rawurlencode($printer) . '/fault'));
    }

    public function deleteAllJobs(): void
    {
        $this->decode(...$this->request('DELETE', '/api/v1/jobs'));
    }

    /** @return array{int, string} code HTTP et corps */
    private function request(string $method, string $path, ?array $json = null): array
    {
        $ch = curl_init($this->baseUrl . $path);
        $options = [
            CURLOPT_CUSTOMREQUEST => $method,
            CURLOPT_RETURNTRANSFER => true,
            CURLOPT_TIMEOUT => 130, // jobs/wait peut durer jusqu'à 120 s
        ];
        if ($json !== null) {
            $options[CURLOPT_POSTFIELDS] = json_encode($json, JSON_THROW_ON_ERROR);
            $options[CURLOPT_HTTPHEADER] = ['Content-Type: application/json'];
        }
        if ($this->auth !== null) {
            $options[CURLOPT_USERPWD] = $this->auth;
        }
        curl_setopt_array($ch, $options);
        $body = curl_exec($ch);
        if ($body === false) {
            throw new \RuntimeException('Printpit injoignable : ' . curl_error($ch));
        }

        return [curl_getinfo($ch, CURLINFO_RESPONSE_CODE), $body];
    }

    private function decode(int $status, string $body): mixed
    {
        if ($status === 204) {
            return null;
        }
        $data = json_decode($body, true, flags: JSON_THROW_ON_ERROR);
        if ($status >= 400) {
            throw new \RuntimeException(sprintf('Printpit %d %s : %s', $status, $data['error'] ?? '?', $data['message'] ?? ''));
        }

        return $data;
    }
}
```

Test PHPUnit : l'étiquette est bien imprimée, et une imprimante hors ligne est détectée.

```php
<?php

declare(strict_types=1);

use PHPUnit\Framework\TestCase;

require_once __DIR__ . '/PrintpitClient.php';

final class ShippingLabelTest extends TestCase
{
    private PrintpitClient $printpit;

    protected function setUp(): void
    {
        $this->printpit = new PrintpitClient(getenv('PRINTPIT_URL') ?: 'http://localhost:8631');
    }

    public function testLabelIsPrinted(): void
    {
        $since = new \DateTimeImmutable();

        // Code applicatif testé : ici, un envoi direct sur le port RAW de la Zebra.
        $socket = stream_socket_client('tcp://localhost:9100', $errno, $errstr, 5);
        fwrite($socket, '^XA^FO50,50^A0N,50,50^FDColis 42^FS^XZ');
        fclose($socket);

        $job = $this->printpit->waitJob(
            [
                'printer' => 'zebra-4x6',
                'language' => 'zpl',
            ],
            '10s',
            $since,
        );

        self::assertNotNull($job, 'aucune étiquette reçue');
        self::assertSame('completed', $job['status']);
        self::assertStringContainsString('Colis 42', $this->printpit->raw($job['id']));
        self::assertStringStartsWith("\x89PNG", $this->printpit->renderPng($job['id']));
    }

    public function testOfflinePrinterIsReported(): void
    {
        $this->printpit->setFault('zebra-4x6', 'offline');
        try {
            usleep(300_000); // le temps que le port se ferme
            $socket = @stream_socket_client('tcp://localhost:9100', $errno, $errstr, 2);
            self::assertFalse($socket, 'la connexion aurait dû être refusée');
        } finally {
            $this->printpit->clearFault('zebra-4x6');
        }
    }
}
```

```sh
PRINTPIT_URL=http://localhost:8631 vendor/bin/phpunit tests
```

### Python

Client avec [`requests`](https://requests.readthedocs.io/) (`pip install requests`), par exemple
`printpit.py` :

```python
"""Client minimal de l'API Printpit (dépendance : requests)."""
import json
import time
from datetime import timezone

import requests


class PrintpitError(RuntimeError):
    pass


class Printpit:
    def __init__(self, base_url="http://localhost:8631", auth=None):
        self.base = base_url.rstrip("/") + "/api/v1"
        self.http = requests.Session()
        self.http.auth = auth  # ("utilisateur", "motdepasse") si PRINTPIT_UI_AUTH est défini

    def _call(self, method, path, allow=(), **kwargs):
        # jobs/wait peut durer jusqu'à 120 s : délai client par défaut au-delà.
        kwargs.setdefault("timeout", 130)
        r = self.http.request(method, self.base + path, **kwargs)
        if r.status_code >= 400 and r.status_code not in allow:
            try:
                err = r.json()
            except ValueError:
                err = {}
            raise PrintpitError(f"{r.status_code} {err.get('error', '?')} : {err.get('message', '')}")
        return r

    def wait_job(self, since=None, timeout="30s", **filters):
        """Attend le prochain travail (filtres : printer, language, status). None si délai dépassé."""
        params = {**filters, "timeout": timeout}
        if since is not None:
            params["since"] = since.astimezone(timezone.utc).isoformat()
        r = self._call("GET", "/jobs/wait", params=params, allow=(408,))
        return None if r.status_code == 408 else r.json()

    def jobs(self, **filters):
        return self._call("GET", "/jobs", params=filters).json()

    def job(self, job_id):
        return self._call("GET", f"/jobs/{job_id}").json()

    def raw(self, job_id):
        return self._call("GET", f"/jobs/{job_id}/raw").content

    def render_png(self, job_id, page=1, timeout=30):
        """Aperçu PNG d'une page une fois le rendu terminé (None : pas de rendu serveur)."""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            job = self.job(job_id)
            if job["renderStatus"] == "none":
                return None
            if job["renderStatus"] == "failed":
                raise PrintpitError(f"rendu échoué : {job.get('renderError', '')}")
            if job["renderStatus"] == "done":
                return self._call("GET", f"/jobs/{job_id}/render/{page}").content
            time.sleep(0.2)
        raise TimeoutError("rendu toujours en cours")

    def set_fault(self, printer, type, once=False, delay_ms=None):
        fault = {"type": type, "once": once}
        if delay_ms is not None:
            fault["delayMs"] = delay_ms
        return self._call("PUT", f"/printers/{printer}/fault", json=fault).json()

    def clear_fault(self, printer):
        return self._call("DELETE", f"/printers/{printer}/fault").json()

    def delete_all_jobs(self):
        self._call("DELETE", "/jobs")

    def events(self):
        """Flux temps réel : génère des couples (type, données)."""
        with self._call("GET", "/events", stream=True, timeout=None) as r:
            event = None
            for line in r.iter_lines(decode_unicode=True):
                if line.startswith("event: "):
                    event = line[7:]
                elif line.startswith("data: ") and event:
                    yield event, json.loads(line[6:])
                    event = None
```

Test [pytest](https://pytest.org/) (`pip install pytest`, puis `pytest`) :

```python
import socket
import time
from datetime import datetime, timezone

import pytest

from printpit import Printpit


@pytest.fixture
def printpit():
    return Printpit("http://localhost:8631")


def print_label(zpl, host="localhost", port=9100):
    """Code applicatif : envoi sur le port RAW (JetDirect) de l'imprimante."""
    with socket.create_connection((host, port), timeout=5) as s:
        s.sendall(zpl.encode())


def test_label_is_printed(printpit):
    since = datetime.now(timezone.utc)
    print_label("^XA^FO50,50^A0N,50,50^FDColis 42^FS^XZ")

    job = printpit.wait_job(since=since, timeout="10s", printer="zebra-4x6", language="zpl")

    assert job is not None, "aucune étiquette reçue"
    assert job["status"] == "completed"
    assert b"Colis 42" in printpit.raw(job["id"])
    assert printpit.render_png(job["id"]).startswith(b"\x89PNG")


def test_offline_printer_is_reported(printpit):
    printpit.set_fault("zebra-4x6", "offline")
    try:
        time.sleep(0.3)  # le temps que le port se ferme
        with pytest.raises(ConnectionRefusedError):
            print_label("^XA^XZ")
    finally:
        printpit.clear_fault("zebra-4x6")
```

Suivre les travaux en direct :

```python
from printpit import Printpit

for event, data in Printpit().events():
    if event == "job.created":
        print(f"n°{data['number']} {data['printer']} {data['language']} {data['size']} o")
```

### React

Tableau de bord des travaux, mis à jour en direct par le flux SSE, avec aperçu de la première
page, téléchargement du brut et boutons de panne. L'API n'envoyant pas d'en-têtes CORS, le
serveur de développement relaie `/api` vers Printpit (même origine pour `fetch`, `EventSource` et
les images). En production, configurez le même relais dans votre serveur web (nginx, Caddy…).

`vite.config.js` :

```js
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  server: {
    // L'API Printpit n'envoie pas d'en-têtes CORS : le serveur de dev la relaie
    // pour que l'application et l'API partagent la même origine.
    proxy: { "/api": "http://localhost:8631" },
  },
});
```

`src/PrintpitJobs.jsx` :

```jsx
import { useEffect, useState } from "react";

const API = "/api/v1"; // relayé vers Printpit par le serveur de dev (voir vite.config.js)

export default function PrintpitJobs({ printer, limit = 20 }) {
  const [jobs, setJobs] = useState([]);
  const [error, setError] = useState(null);

  useEffect(() => {
    const ctrl = new AbortController();
    const params = new URLSearchParams({ limit: String(limit) });
    if (printer) params.set("printer", printer);

    fetch(`${API}/jobs?${params}`, { signal: ctrl.signal })
      .then((r) => (r.ok ? r.json() : Promise.reject(new Error(`HTTP ${r.status}`))))
      .then((data) => setJobs(data.jobs))
      .catch((e) => e.name !== "AbortError" && setError(e.message));

    // Flux temps réel : chaque événement porte le travail complet (ou son id).
    const es = new EventSource(`${API}/events`);
    const mine = (job) => !printer || job.printer === printer;
    es.addEventListener("job.created", (e) => {
      const job = JSON.parse(e.data);
      if (mine(job)) setJobs((list) => [job, ...list].slice(0, limit));
    });
    es.addEventListener("job.updated", (e) => {
      const job = JSON.parse(e.data);
      setJobs((list) => list.map((j) => (j.id === job.id ? job : j)));
    });
    es.addEventListener("job.deleted", (e) => {
      const id = JSON.parse(e.data);
      setJobs((list) => list.filter((j) => j.id !== id));
    });
    es.addEventListener("jobs.cleared", () => setJobs([]));

    return () => {
      ctrl.abort();
      es.close();
    };
  }, [printer, limit]);

  const setFault = (type) =>
    fetch(`${API}/printers/${printer}/fault`, type
      ? { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ type, once: false }) }
      : { method: "DELETE" });

  if (error) return <p role="alert">Printpit injoignable : {error}</p>;

  return (
    <section>
      {printer && (
        <p>
          <button onClick={() => setFault("media-empty")}>Simuler « plus de papier »</button>{" "}
          <button onClick={() => setFault(null)}>Lever la panne</button>
        </p>
      )}
      <table>
        <thead>
          <tr><th>N°</th><th>Imprimante</th><th>Langage</th><th>Statut</th><th>Aperçu</th><th /></tr>
        </thead>
        <tbody>
          {jobs.map((job) => (
            <tr key={job.id}>
              <td>{job.number}</td>
              <td>{job.printer}</td>
              <td>{job.language}</td>
              <td>{job.status}</td>
              <td>
                {job.renderStatus === "done" ? (
                  <img src={`${API}/jobs/${job.id}/render/1`} alt={`Page 1 du travail ${job.number}`} height={120} />
                ) : (
                  job.renderStatus
                )}
              </td>
              <td><a href={`${API}/jobs/${job.id}/raw?download=1`}>Brut</a></td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
```

```jsx
<PrintpitJobs printer="zebra-4x6" />
```

Avec `PRINTPIT_UI_AUTH`, faites ajouter l'en-tête `Authorization` par le relais : `EventSource`
ne permet pas d'envoyer d'en-têtes.

## Configuration

Tout se règle par variables d'environnement.

| Variable | Défaut | Rôle |
| --- | --- | --- |
| `PRINTPIT_DATA` | `/data` | Dossier de stockage (imprimantes créées dans l'IHM, travaux) |
| `PRINTPIT_UI_ADDR` | `:8631` | Adresse d'écoute de l'IHM et de l'API |
| `PRINTPIT_CONFIG` | _(vide)_ | Chemin du fichier YAML d'imprimantes |
| `PRINTPIT_UI_AUTH` | _(vide)_ | `utilisateur:motdepasse` : active l'authentification Basic (sauf `/api/v1/health`) |
| `PRINTPIT_RAW_IDLE_TIMEOUT` | `3s` | Inactivité après laquelle un travail RAW est considéré comme terminé |
| `PRINTPIT_MAX_JOBS` | `1000` | Nombre maximal de travaux conservés (`0` : sans limite) |
| `PRINTPIT_MAX_AGE` | `0` | Durée maximale de conservation, ex. `72h` (`0` : désactivé) |
| `PRINTPIT_MAX_JOB_SIZE` | `268435456` | Taille maximale d'un travail, en octets (256 Mio) |
| `PRINTPIT_IPP_ADDR` | `:631` | Adresse IPP et IPPS (même port, TLS détecté au premier octet) |
| `PRINTPIT_LPD_ADDR` | `:515` | Adresse LPD (RFC 1179) |
| `PRINTPIT_SNMP_ADDR` | `:161` | Adresse UDP de l'agent SNMP v1/v2c (lecture seule) |
| `PRINTPIT_SNMP_COMMUNITY` | `public` | Communauté générique (désigne la première imprimante) ; la communauté égale au slug choisit l'imprimante |
| `PRINTPIT_MDNS` | `true` | Annonces mDNS / DNS-SD |
| `PRINTPIT_MDNS_IFACE` | _(vide)_ | Interface des annonces (vide : toutes les interfaces multicast) |
| `PRINTPIT_MDNS_HOST` | `printpit` | Nom d'hôte mDNS dédié, annoncé en `<nom>.local` |
| `PRINTPIT_HOSTNAME` | _(vide)_ | Hôte des URI quand la requête n'en fournit pas (vide : nom d'hôte du système) |
| `PRINTPIT_TLS_CERT`, `PRINTPIT_TLS_KEY` | _(vides)_ | Certificat et clé PEM pour IPPS (vides : certificat auto-signé dans `<DATA>/tls/`) |
| `PRINTPIT_RENDER_WORKERS` | `2` | Rendus d'aperçus simultanés (entier ≥ 1) |
| `PRINTPIT_RENDER_TIMEOUT` | `30s` | Délai maximal d'un rendu (durée > 0) ; au-delà, le moteur est tué et le rendu est `failed` |
| `PRINTPIT_RENDER_MAX_PAGES` | `200` | Pages rendues au plus par travail (entier ≥ 1) |
| `PRINTPIT_RENDER_DPI` | `150` | Résolution maximale des aperçus PWG/URF et Ghostscript (entier dans [24, 600]) |

Une adresse définie **vide** (ex. `PRINTPIT_LPD_ADDR=`) désactive le service. Un service qui ne peut
pas écouter (port déjà pris) est signalé dans les logs et dans `/api/v1/services`, sans arrêter
Printpit.

## Ports

| Port | Usage |
| --- | --- |
| 8631 | IHM web et API REST |
| 9100 et suivants | Un port RAW (JetDirect) par imprimante, entre 1024 et 65535 |
| 631 | IPP et IPPS (TLS), toutes imprimantes : `ipp://<hôte>:631/ipp/print/<slug>` |
| 515 | LPD : file d'attente = slug (`lpr -H <hôte> -P <slug>`) |
| 161/UDP | SNMP v1/v2c en lecture seule |
| 5353/UDP | mDNS (multicast IPv4 224.0.0.251 ; les adresses IPv6 de l'hôte sont annoncées en AAAA) |

### Ports inférieurs à 1024

L'image s'exécute en utilisateur non-root (65532). Le binaire porte la capacité
`cap_net_bind_service`, ce qui lui permet d'écouter sur un port privilégié, par exemple
IPP (631), LPD (515) et SNMP (161). Si votre moteur d'images perd cet attribut étendu et que
l'écoute échoue (service en erreur dans `/api/v1/services`), exécutez le conteneur en root
(`user: "0:0"` dans le compose). Les ports RAW des imprimantes restent limités à 1024-65535.

## Protocoles réseau

Chaque imprimante active indépendamment RAW, IPP et LPD (champs `raw`, `ipp`, `lpd` dans l'API et
l'IHM) ; `mdns` règle son annonce. Tous les travaux passent par le même traitement (taille maximale,
détection du langage, pannes) et indiquent leur protocole (`raw`, `ipp`, `ipps`, `lpd`) ; la liste
des travaux se filtre par `protocol`.

```sh
# État des services réseau
curl -s http://localhost:8631/api/v1/services
# {"ipp":{"enabled":true,"listening":true,"addr":"[::]:631"},
#  "lpd":{"enabled":true,"listening":true,"addr":"[::]:515"},
#  "mdns":{"enabled":true,"listening":true},
#  "snmp":{"enabled":true,"listening":true,"addr":"[::]:161"}}

# Vérifier qu'un service écoute (ex. dans un script de test)
curl -s http://localhost:8631/api/v1/services | jq -e '.ipp.listening'

# Imprimer un PDF en IPP (CUPS) puis le retrouver
ipptool -tf doc.pdf ipp://<hôte>:631/ipp/print/bureau print-job.test
curl -s "http://localhost:8631/api/v1/jobs?printer=bureau&protocol=ipp"

# LPD et SNMP
lpr -H <hôte> -P bureau doc.pdf
snmpwalk -v2c -c bureau <hôte> 1.3.6.1.2.1.25.3.2.1.3
```

### IPP et IPPS

IPP et IPPS partagent le port 631 : une connexion qui commence par une poignée de main TLS est
servie en IPPS, les autres en IPP clair. Les URI annoncées sont `ipp://<hôte>:631/ipp/print/<slug>`
et `ipps://…` avec le même chemin. Opérations prises en charge : Print-Job, Validate-Job,
Create-Job, Send-Document, Close-Job, Cancel-Job, Cancel-My-Jobs, Get-Job-Attributes, Get-Jobs,
Get-Printer-Attributes, Identify-Printer. L'icône annoncée (`printer-icons`) est servie par l'IHM
sur `/icons/printer-128.png`, accessible sans authentification.

Les attributs de travail reçus (`copies`, `media`, `media-col`, `sides`, `finishings`, `page-ranges`,
`print-content-optimize`, `print-rendering-intent`, `overrides`…) sont conservés tels quels dans le
détail du travail, sans contrôle de leurs valeurs : Printpit montre ce que le client a demandé.

**Documents compressés** : un document envoyé avec `compression=gzip` est conservé décompressé. Si
le flux gzip est invalide, seuls les octets décompressés avant l'erreur sont conservés ; le travail
est enregistré `rejected` (« Flux interrompu après N octets ») et le client reçoit
`client-error-compression-error`.

**Travaux créés (Create-Job)** : sans Send-Document `last-document=true` ni Close-Job pendant
`multiple-operation-time-out` (600 s), le travail est abandonné (`abort-job`) : il est enregistré
`rejected` (« Travail abandonné : dernier document jamais reçu après N octets ») avec les documents
déjà reçus, même s'il n'en a reçu aucun.

**Numéros de travail** : `job-id` (et le numéro affiché dans l'IHM) reprend au plus grand numéro
présent en base au démarrage. Après effacement des travaux (ou purge par rétention) puis
redémarrage, les numéros recommencent donc et peuvent réutiliser ceux de travaux supprimés.

**Consommables** : `printer-supply` annonce un toner noir (plus cyan, magenta et jaune pour une
imprimante couleur) à un niveau **fixe de 80 %**, que les pannes ne modifient pas. L'état réel
simulé se lit dans `printer-state` / `printer-state-reasons` (ex. `media-empty-error`) et via SNMP.

**Certificat** : sans `PRINTPIT_TLS_CERT` / `PRINTPIT_TLS_KEY`, Printpit génère au premier démarrage
un certificat auto-signé dans `<DATA>/tls/` (`cert.pem`, `key.pem`, soit `/data/tls/` dans l'image),
valable pour le nom d'hôte (`<hôte>` et `<hôte>.local`) et `<PRINTPIT_MDNS_HOST>.local`. Il est
réutilisé ensuite, et régénéré automatiquement s'il lui manque l'un de ces noms (SAN), par exemple
après un changement de `PRINTPIT_MDNS_HOST`. Pour forcer sa régénération, supprimez le dossier
`<DATA>/tls/` puis redémarrez :

```sh
docker run --rm -v printpit_printpit-data:/data alpine rm -rf /data/tls
docker compose restart printpit
```

Les clients affichent un avertissement de certificat non approuvé : c'est attendu avec un
certificat auto-signé. Fournissez vos propres fichiers PEM pour l'éviter.

**Conformité** : `scripts/ipptool` exécute la suite `ipp-everywhere.test` de CUPS dans un
conteneur jetable (`--network host`) ; le preset `office-a4` la passe sans échec en IPP et en IPPS.

```sh
scripts/ipptool ipp://127.0.0.1:631/ipp/print/bureau
scripts/ipptool ipps://127.0.0.1:631/ipp/print/bureau
scripts/ipptool -f doc.pdf ipp://127.0.0.1:631/ipp/print/bureau print-job.test
```

Le script récupère dans les sources CUPS de la version installée les documents d'exemple absents
du paquet Debian, et saute (en le signalant) les tests d'échantillons PWG Raster, distribués à part.

### SNMP

L'agent répond en lecture seule (v1 et v2c) aux OID usuels (system, Host Resources, Printer MIB).
Printpit n'ayant qu'une adresse IP pour toutes ses imprimantes, **la communauté choisit
l'imprimante** : communauté = slug (`-c bureau`) ; la communauté générique
(`PRINTPIT_SNMP_COMMUNITY`, `public` par défaut) désigne la première imprimante par ordre de slug.

## Découverte (mDNS / DNS-SD)

Chaque imprimante dont `mdns` est actif est annoncée en `_ipp._tcp` et `_ipps._tcp` si IPP est
actif (sous-types `_universal` pour AirPrint et `_print`), `_printer._tcp` si LPD est actif, et
`_pdl-datastream._tcp` si RAW est actif, avec les enregistrements TXT attendus (`rp`, `pdl`, `URF`,
`Color`, `Duplex`, `UUID`…). L'annonce est retirée quand l'imprimante est supprimée ou désactivée.

**Réseau hôte obligatoire** : le multicast mDNS ne traverse pas le réseau bridge de Docker ; gardez
`network_mode: host` (fourni dans le compose). Le mDNS ne traverse pas non plus les routeurs ni la
plupart des VPN : les postes doivent être sur le même segment réseau.

**Coexistence avec avahi-daemon** : Printpit embarque son propre répondeur mDNS sur le port 5353,
ouvert avec `SO_REUSEADDR`/`SO_REUSEPORT` ; il cohabite donc avec un `avahi-daemon` (ou
`mDNSResponder`) de l'hôte. Pour ne pas entrer en concurrence avec le nom de l'hôte, il annonce un
nom d'hôte dédié, `PRINTPIT_MDNS_HOST` (défaut `printpit`, soit `printpit.local`), qui doit être
unique sur le réseau : Printpit n'effectue pas de sondage de conflit (RFC 6762 § 8) ; si deux
instances tournent sur le même réseau, donnez-leur des noms différents. Les requêtes unicast
adressées au port 5353 sont reçues par un seul des processus qui partagent ce port (comportement du
noyau) : une telle requête peut donc être traitée par avahi plutôt que par Printpit ; les clients
courants interrogent en multicast et ne sont pas concernés.

## Sécurité

En `network_mode: host` sans `PRINTPIT_UI_AUTH`, tout poste du réseau local peut créer des
imprimantes via l'API, ce qui ouvre des ports (≥ 1024) sur l'hôte. Définissez `PRINTPIT_UI_AUTH`
sur un réseau partagé ; l'authentification Basic circule en clair sur HTTP, ne l'exposez donc pas
hors d'un réseau de confiance.

## Joindre Printpit depuis une autre stack Docker

Avec `network_mode: host`, Printpit écoute sur l'hôte : depuis un autre conteneur, utilisez
l'**adresse IP de l'hôte** (ou `host.docker.internal` avec `extra_hosts: ["host.docker.internal:host-gateway"]`),
et non `localhost`, qui désignerait le conteneur appelant.

```sh
printf '^XA^FDtest^FS^XZ' | nc <ip-de-l-hôte> 9100
```

Variante bridge : retirez `network_mode: host`, publiez les ports (`"8631:8631"`, `"631:631"`,
`"515:515"`, `"161:161/udp"`, `"9100:9100"`, et à la main ceux des imprimantes créées dans
l'interface) et joignez Printpit par le nom du service sur le réseau commun des stacks ; la
découverte automatique (mDNS) n'y fonctionne pas.

## Images

| Tag | Base | Taille (système de fichiers / compressée) | Rendus côté serveur |
| --- | --- | --- | --- |
| `latest` | `scratch` (binaire statique) | 18,5 Mo / 8,3 Mo | PWG Raster, URF, ZPL, EPL, ESC/POS ; PDF affiché par pdf.js dans l'interface ; PostScript et PCL capturés sans aperçu |
| `full` | Alpine 3.24 + Ghostscript et GhostPCL 10.08.0 | 67,6 Mo / 35,1 Mo | Tout ce que rend `latest`, plus PostScript, PDF (Ghostscript) et PCL (GhostPCL) |

Tailles mesurées sur le système de fichiers dépaqueté (`docker export`) et sur l'archive
`docker save`. Les deux images ont le même binaire, les mêmes ports, volume, utilisateur (65532)
et healthcheck ; la variante active est annoncée par `GET /api/v1/health` (`"variant":"full"`
quand `gs` et `gpcl6` sont présents).

```sh
docker build -t printpit:latest .                 # cible par défaut
docker build --target full -t printpit:full .     # compile Ghostscript et GhostPCL (quelques minutes)
scripts/test-full                                 # recette de l'image full
```

Construire une version étiquetée : `docker build --target latest --build-arg VERSION=1.0.0 -t printpit:1.0.0 .`

GhostPCL n'étant pas empaqueté par Alpine, l'image `full` compile `gs` et `gpcl6` depuis l'archive
officielle [ghostpdl-10.08.0.tar.gz](https://github.com/ArtifexSoftware/ghostpdl-downloads/releases/download/gs10080/ghostpdl-10.08.0.tar.gz)
(somme SHA-512 publiée avec la [release gs10080](https://github.com/ArtifexSoftware/ghostpdl-downloads/releases/tag/gs10080),
vérifiée à la construction). Ghostscript et GhostPCL sont distribués par Artifex sous licence
[AGPL-3.0-or-later](https://www.gnu.org/licenses/agpl-3.0.html) : l'image `full` est donc sous
`MIT AND AGPL-3.0-or-later` (label OCI `org.opencontainers.image.licenses`) ; le texte de licence
de ghostpdl et ceux des bibliothèques compilées dans `gs` et `gpcl6` (FreeType, libjpeg, libpng,
zlib, Little CMS, OpenJPEG, jbig2dec, Brotli, polices) sont copiés dans `/opt/ghostpdl/share/licenses/`
(les images `latest` et `full` contiennent aussi `LICENSE`, `THIRD_PARTY.md` et les textes de
licence complets des modules Go et paquets npm embarqués sous `/licenses/`)
et les sources de la version exacte sont au lien ci-dessus (labels `io.printpit.ghostpdl.version` et `io.printpit.ghostpdl.source`).

## Publication (Docker Hub)

La CI (`.github/workflows/ci.yml`, sur chaque push et pull request) lance les tests Go et de l'IHM,
le contrôle des licences, la construction des images `latest` (taille < 25 Mio) et `full`
(`scripts/test-full`) et la conformité IPP (`ipp://` et `ipps://`). Elle ne publie rien.

La publication est une décision de l'utilisateur ; rien n'est publié tant que vous ne l'avez pas
déclenchée. Le workflow `.github/workflows/release.yml` ne s'exécute que sur un tag `v*` et seulement
si les secrets existent (sinon il se contente de signaler qu'il saute la publication) :

1. Sur Docker Hub, créer un jeton d'accès (Account settings → Personal access tokens) et le dépôt
   cible.
2. Dans GitHub : Settings → Secrets and variables → Actions → créer les secrets
   `DOCKERHUB_USERNAME` et `DOCKERHUB_TOKEN`.
3. Le nom d'image par défaut, `printpit/printpit`, est un exemple : **remplacez-le par votre propre
   espace de noms Docker Hub** en créant la variable de dépôt `DOCKERHUB_IMAGE` (par exemple
   `monespace/printpit`) au même endroit (onglet Variables).
4. Pousser un tag : `git tag v1.0.0 && git push origin v1.0.0`.

Le workflow construit pour `linux/amd64` et `linux/arm64` et publie `<image>:1.0.0`, `<image>:latest`,
`<image>:1.0.0-full` et `<image>:full` (une préversion, tag contenant `-` comme `v1.0.0-rc1`, ne pousse ni
`:latest` ni `:full`). La publication attend la réussite de la CI. Le build arm64 de `full` compile ghostpdl sous
QEMU : comptez longtemps (le job a un délai de 4 h). Aucune branche n'est jamais poussée par la CI.

## Contribution

Les commandes Go passent par `./scripts/go` (Go n'est pas requis sur l'hôte), l'IHM par
`scripts/build-web`. Avant une pull request : `./scripts/go test ./...`, `./scripts/go vet ./...`,
`gofmt -l .` (sortie vide) et `scripts/check-licenses`. Toute nouvelle dépendance Go doit avoir une
licence MIT, BSD-2/3-Clause, Apache-2.0, ISC ou MPL-2.0 ; régénérer ensuite `THIRD_PARTY.md` et le
dossier versionné `licenses/` (textes complets copiés dans les images) avec
`scripts/check-licenses --write`, qui échoue s'il manque un texte. Les dépendances npm embarquées
dans l'IHM sont à ajouter à la main à `THIRD_PARTY.md` et à `NPM_PACKAGES` dans le script. Commentaires et messages de commit en français.

## Licence

Printpit est sous licence [MIT](LICENSE). Les composants tiers (modules Go, dépendances de l'IHM,
Ghostscript et GhostPCL de l'image `full`, sous AGPL-3.0-or-later) et leurs licences sont listés dans
[`THIRD_PARTY.md`](THIRD_PARTY.md).
