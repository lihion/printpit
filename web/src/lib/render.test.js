// Tests de la logique pure de l'onglet Rendu (node --test, sans dépendance).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { renderMode, unavailableMessage, pageCount, decodeText, browserFallback } from './render.js';

const job = (o) => ({ language: 'zpl', renderable: true, renderStatus: 'none', pages: 0, ...o });

test('rendu serveur : statut du rendu prioritaire', () => {
  assert.equal(renderMode(job({ renderStatus: 'done', pages: 2 }), 'latest'), 'pages');
  assert.equal(renderMode(job({ renderStatus: 'pending' }), 'latest'), 'pending');
  assert.equal(renderMode(job({ renderStatus: 'failed', renderError: 'x' }), 'latest'), 'failed');
  // PDF rendu par le serveur dans l'image full.
  assert.equal(renderMode(job({ language: 'pdf', renderStatus: 'done', pages: 1 }), 'full'), 'pages');
  assert.equal(renderMode(job({ language: 'postscript', renderStatus: 'pending' }), 'full'), 'pending');
});

test('rendu serveur attendu mais pas encore commencé : en cours', () => {
  assert.equal(renderMode(job({ renderable: true, renderStatus: 'none' }), 'latest'), 'pending');
  assert.equal(renderMode(job({ language: 'pdf', renderable: true, renderStatus: 'none' }), 'full'), 'pending');
});

test('PDF sans rendu serveur : pdf.js', () => {
  assert.equal(renderMode(job({ language: 'pdf', renderable: false }), 'latest'), 'pdfjs');
  assert.equal(renderMode(job({ language: 'pdf', renderable: false }), 'full'), 'pdfjs');
  assert.equal(renderMode(job({ language: 'pdf', renderable: false }), undefined), 'pdfjs');
});

test('texte : affichage brut', () => {
  assert.equal(renderMode(job({ language: 'text', renderable: false }), 'latest'), 'text');
});

test('sans aperçu : PS/PCL dans latest, binaire, statut inconnu', () => {
  assert.equal(renderMode(job({ language: 'postscript', renderable: false }), 'latest'), 'unavailable');
  assert.equal(renderMode(job({ language: 'pcl', renderable: false }), 'latest'), 'unavailable');
  assert.equal(renderMode(job({ language: 'binary', renderable: false }), 'latest'), 'unavailable');
  assert.equal(renderMode(job({ renderStatus: undefined, renderable: false }), 'latest'), 'unavailable');
  assert.equal(renderMode(job({ language: 'binary', renderable: false, renderStatus: 'none' }), 'latest'), 'unavailable');
  assert.equal(renderMode(null, 'latest'), 'unavailable');
});

test('message sans aperçu selon le langage et la variante', () => {
  const ps = job({ language: 'postscript', renderable: false });
  assert.equal(unavailableMessage(ps, 'latest'), "Aperçu disponible dans l'image printpit:full");
  assert.equal(unavailableMessage(job({ language: 'pcl', renderable: false }), 'latest'), "Aperçu disponible dans l'image printpit:full");
  assert.equal(unavailableMessage(job({ language: 'binary', renderable: false }), 'latest'), 'Aucun aperçu pour ce langage.');
  assert.equal(unavailableMessage(ps, 'full'), 'Aucun aperçu pour ce travail.');
});

test('nombre de pages affichées', () => {
  assert.equal(pageCount(job({ pages: 3 })), 3);
  assert.equal(pageCount(job({ pages: 0 })), 1);
  assert.equal(pageCount(job({ pages: undefined })), 1);
});

test('décodage texte : UTF-8 tronqué, contrôle, binaire', () => {
  const enc = new TextEncoder();
  assert.equal(decodeText(enc.encode('Bonjour\n\tété')), 'Bonjour\n\tété');
  // Séquence « é » coupée en fin de tampon : retirée.
  const cut = enc.encode('abcé').subarray(0, 4);
  assert.equal(decodeText(cut), 'abc');
  assert.equal(decodeText(new Uint8Array([0x41, 0x00, 0x42])), null);
  assert.equal(decodeText(new Uint8Array([0xff, 0xfe, 0x41])), null);
  assert.equal(decodeText(null), null);
});

test('PDF au rendu serveur échoué : repli pdf.js proposé puis choisi', () => {
  const failedPdf = job({ language: 'pdf', renderStatus: 'failed', renderError: 'gs : erreur' });
  assert.equal(browserFallback(failedPdf), true);
  // Sans choix de l'utilisateur, l'échec reste affiché.
  assert.equal(renderMode(failedPdf, 'full'), 'failed');
  assert.equal(renderMode(failedPdf, 'full', false), 'failed');
  // « Afficher avec le navigateur » : rendu par pdf.js.
  assert.equal(renderMode(failedPdf, 'full', true), 'pdfjs');
  // Aucun repli pour un autre langage ou un rendu non échoué.
  assert.equal(browserFallback(job({ language: 'postscript', renderStatus: 'failed' })), false);
  assert.equal(browserFallback(job({ language: 'pdf', renderStatus: 'done', pages: 1 })), false);
  assert.equal(browserFallback(null), false);
  assert.equal(renderMode(job({ language: 'postscript', renderStatus: 'failed' }), 'full', true), 'failed');
  assert.equal(renderMode(job({ language: 'pdf', renderStatus: 'done', pages: 1 }), 'full', true), 'pages');
});
