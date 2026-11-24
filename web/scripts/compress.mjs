// Précompression des assets texte de l'IHM construite (appelé par « npm run
// build », donc par scripts/build-web comme par l'étape web du Dockerfile).
//
// Chaque fichier texte (js, mjs, css, html, svg, json) d'au moins 1 Kio est
// remplacé par sa version gzip -9 « nom.gz » : seul le .gz est embarqué dans le
// binaire, internal/webui le sert avec Content-Encoding: gzip (ou le
// décompresse pour un client qui n'accepte pas gzip). La page d'entrée
// index.html, lue directement par le serveur, n'est jamais compressée.
import { readdirSync, readFileSync, writeFileSync, unlinkSync, statSync } from 'node:fs';
import { join, relative, extname } from 'node:path';
import { gzipSync, constants } from 'node:zlib';

const TEXT = new Set(['.js', '.mjs', '.css', '.html', '.svg', '.json']);
const MIN_SIZE = 1024;

const root = process.argv[2] ?? 'dist';

function walk(dir) {
  for (const name of readdirSync(dir)) {
    const file = join(dir, name);
    if (statSync(file).isDirectory()) {
      walk(file);
      continue;
    }
    if (relative(root, file) === 'index.html' || !TEXT.has(extname(name))) continue;
    const data = readFileSync(file);
    if (data.length < MIN_SIZE) continue;
    // Sans horodatage ni nom : sortie reproductible d'une construction à l'autre.
    const gz = gzipSync(data, { level: constants.Z_BEST_COMPRESSION });
    writeFileSync(file + '.gz', gz);
    unlinkSync(file);
    console.log(`${relative(root, file)} : ${data.length} → ${gz.length} octets (gzip)`);
  }
}

walk(root);
