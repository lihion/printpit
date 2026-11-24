# Printpit

[![CI](https://github.com/printpit/printpit/actions/workflows/ci.yml/badge.svg)](https://github.com/printpit/printpit/actions/workflows/ci.yml)

Printpit est une imprimante virtuelle qui capture les travaux d'impression, à la manière de
[Mailpit](https://mailpit.axllent.org/) pour les e-mails. Votre application imprime vers Printpit
comme vers une vraie imprimante ; vous inspectez ensuite les travaux reçus (langage détecté,
taille, contenu brut) dans une interface web ou via une API REST, sans papier ni matériel.

Fonctionnalités de cette version :

- imprimantes virtuelles sur le port RAW (JetDirect, TCP 9100 et suivants), en IPP/IPPS (port 631,
  conforme IPP Everywhere) et en LPD (port 515) ;
- découverte automatique sur le réseau local (mDNS / DNS-SD, AirPrint, Mopria) : les postes Windows,
  macOS, Linux, iOS et Android voient les imprimantes sans configuration ;
- agent SNMP en lecture seule (port 161/UDP) pour les outils de supervision et les assistants d'ajout ;
- détection du langage reçu : PDF, PostScript, PCL, PWG Raster, URF, ZPL, EPL, ESC/POS, texte (sinon binaire) ;
- interface web temps réel et API REST (attente d'un travail, simulation de pannes) ;
- imprimantes déclarées dans l'interface, dans un fichier YAML ou par l'API ;
- image Docker minimale (binaire statique, base `scratch`, moins de 25 Mio) et image `full`
  (Ghostscript et GhostPCL) qui rend aussi PostScript, PCL et PDF côté serveur (voir [Images](#images)).

## Démarrage rapide

```sh
git clone https://github.com/printpit/printpit.git && cd printpit
docker compose up -d --build
```

L'interface est disponible sur <http://localhost:8631>. Le `compose.yaml` fourni déclare trois
imprimantes (voir `printpit.example.yaml`) : une Zebra 4×6 sur le port 9100, un ticket 80 mm sur
le port 9101 et « Bureau A4 » (bureautique couleur recto-verso) en IPP/IPPS et sur le port 9102.
Les postes du réseau local découvrent « Bureau A4 » d'eux-mêmes (voir [Découverte](#découverte-mdns--dns-sd)
et la recette pas à pas dans [`docs/recette.md`](docs/recette.md)).

Envoyer une étiquette de test :

```sh
printf '^XA^FO50,50^ADN,36,20^FDBonjour^FS^XZ' | nc -q1 <hôte> 9100
```

Le travail apparaît aussitôt dans l'interface, et sur `http://<hôte>:8631/api/v1/jobs`.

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
- Le texte EPL et ESC/POS est dessiné avec la police Go Mono : une approximation des polices
  résidentes des imprimantes, pas une reproduction exacte.
- Dans l'image `full`, un PDF dont le rendu Ghostscript échoue peut encore être affiché par pdf.js
  dans l'interface (bouton « Afficher avec le navigateur »).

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
| `latest` | `scratch` (binaire statique) | 18,3 Mo / 8,3 Mo | PWG Raster, URF, ZPL, EPL, ESC/POS ; PDF affiché par pdf.js dans l'interface ; PostScript et PCL capturés sans aperçu |
| `full` | Alpine 3.24 + Ghostscript et GhostPCL 10.08.0 | 67,2 Mo / 35,0 Mo | Tout ce que rend `latest`, plus PostScript, PDF (Ghostscript) et PCL (GhostPCL) |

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
