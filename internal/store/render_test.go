package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/job"
)

func readPage(t *testing.T, s *Store, id string, n int) string {
	t.Helper()
	rc, err := s.OpenPage(id, n)
	require.NoError(t, err)
	defer rc.Close()
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(b)
}

func TestStoreWritePageAtomic(t *testing.T) {
	s := newStore(t)
	const id = "J1"
	_, _, err := s.WriteRaw(id, strings.NewReader("brut"), 0)
	require.NoError(t, err)

	require.NoError(t, s.WritePage(id, 1, strings.NewReader("page-1")))
	assert.Equal(t, "page-1", readPage(t, s, id, 1))
	assert.FileExists(t, filepath.Join(s.dir, "jobs", id, "render", "1.png"))

	// Réécriture interrompue : l'ancienne page reste intacte, aucun temporaire ne subsiste.
	err = s.WritePage(id, 1, &failAfter{data: "nouv", err: errors.New("coupure")})
	require.Error(t, err)
	assert.Equal(t, "page-1", readPage(t, s, id, 1))
	// Première écriture interrompue : la page n'existe pas.
	err = s.WritePage(id, 2, &failAfter{data: "nouv", err: errors.New("coupure")})
	require.Error(t, err)
	_, err = s.OpenPage(id, 2)
	assert.ErrorIs(t, err, ErrNotFound)
	entries, err := os.ReadDir(filepath.Join(s.dir, "jobs", id, "render"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "1.png", entries[0].Name())
	tmp, err := os.ReadDir(filepath.Join(s.dir, "tmp"))
	require.NoError(t, err)
	assert.Empty(t, tmp, "aucun temporaire restant")

	// Le brut n'est jamais touché.
	rc, err := s.OpenRaw(id)
	require.NoError(t, err)
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	assert.Equal(t, "brut", string(b))

	// Page absente, numéro invalide, identifiant invalide.
	_, err = s.OpenPage(id, 9)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = s.OpenPage(id, 0)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Error(t, s.WritePage(id, 0, strings.NewReader("x")))
	assert.Error(t, s.WritePage("../x", 1, strings.NewReader("x")))
}

func TestStoreWritePageDoesNotRecreateJobDir(t *testing.T) {
	s := newStore(t)
	err := s.WritePage("ABSENT", 1, strings.NewReader("x"))
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = os.Stat(filepath.Join(s.dir, "jobs", "ABSENT"))
	assert.True(t, os.IsNotExist(err), "le dossier d'un travail supprimé n'est pas recréé")
}

func TestStoreRemoveRender(t *testing.T) {
	s := newStore(t)
	const id = "J1"
	_, _, err := s.WriteRaw(id, strings.NewReader("brut"), 0)
	require.NoError(t, err)
	require.NoError(t, s.WritePage(id, 1, strings.NewReader("p")))
	require.NoError(t, s.RemoveRender(id))
	_, err = s.OpenPage(id, 1)
	assert.ErrorIs(t, err, ErrNotFound)
	// Idempotent, et le brut reste.
	require.NoError(t, s.RemoveRender(id))
	rc, err := s.OpenRaw(id)
	require.NoError(t, err)
	_ = rc.Close()
}

func TestStoreDeleteJobRemovesRender(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := newJob("J1", "p", time.Now())
	_, _, err := s.WriteRaw(j.ID, strings.NewReader("brut"), 0)
	require.NoError(t, err)
	require.NoError(t, s.InsertJob(ctx, j))
	require.NoError(t, s.WritePage(j.ID, 1, strings.NewReader("p")))

	require.NoError(t, s.DeleteJob(ctx, j.ID))
	_, err = os.Stat(filepath.Join(s.dir, "jobs", j.ID))
	assert.True(t, os.IsNotExist(err))
	_, err = s.OpenPage(j.ID, 1)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestListJobsFilterRenderStatus(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	base := time.Now()
	pending := newJob("P1", "p", base)
	pending.RenderStatus = job.RenderPending
	done := newJob("D1", "p", base.Add(time.Second))
	done.RenderStatus = job.RenderDone
	require.NoError(t, s.InsertJob(ctx, pending))
	require.NoError(t, s.InsertJob(ctx, done))
	// Travail enregistré avant l'ajout des rendus : pas de renderStatus dans le JSON.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO jobs (id, number, printer, status, language, received_at, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"OLD", 99, "p", "completed", "zpl", base.UnixNano(), `{"id":"OLD","printer":"p","status":"completed","language":"zpl","pages":1}`)
	require.NoError(t, err)

	got, total, err := s.ListJobs(ctx, job.Filter{RenderStatus: job.RenderPending})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, []string{"P1"}, ids(got))

	got, _, err = s.ListJobs(ctx, job.Filter{RenderStatus: job.RenderNone})
	require.NoError(t, err)
	assert.Equal(t, []string{"OLD"}, ids(got))

	old, err := s.GetJob(ctx, "OLD")
	require.NoError(t, err)
	assert.Equal(t, job.RenderNone, old.RenderStatus, "absent = none")
}

func TestSetRenderResult(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := newJob("J1", "p", time.Now())
	j.Size = 42
	j.Reason = "motif"
	j.RenderStatus = job.RenderPending
	require.NoError(t, s.InsertJob(ctx, j))

	got, err := s.SetRenderResult(ctx, j.ID, job.RenderFailed, "cassé", 3)
	require.NoError(t, err)
	assert.Equal(t, job.RenderFailed, got.RenderStatus)
	assert.Equal(t, "cassé", got.RenderError)
	assert.Equal(t, 3, got.Pages)
	assert.Equal(t, int64(42), got.Size)
	assert.Equal(t, "motif", got.Reason)
	assert.Equal(t, job.StatusCompleted, got.Status)

	// Pages déjà connues : conservées.
	got, err = s.SetRenderResult(ctx, j.ID, job.RenderDone, "", 7)
	require.NoError(t, err)
	assert.Equal(t, 3, got.Pages)
	assert.Empty(t, got.RenderError)
	stored, err := s.GetJob(ctx, j.ID)
	require.NoError(t, err)
	assert.Equal(t, got, stored)

	_, err = s.SetRenderResult(ctx, "ABSENT", job.RenderDone, "", 1)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestUpdateJobKeepsRenderResult(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := newJob("J1", "p", time.Now())
	j.Status = job.StatusHeld
	j.RenderStatus = job.RenderPending
	require.NoError(t, s.InsertJob(ctx, j))
	_, err := s.SetRenderResult(ctx, j.ID, job.RenderDone, "", 2)
	require.NoError(t, err)

	// Copie périmée (lue avant la fin du rendu) : le résultat du rendu survit.
	stale := j
	stale.Status = job.StatusCompleted
	applied, err := s.UpdateJobIfStatus(ctx, stale, job.StatusHeld)
	require.NoError(t, err)
	require.True(t, applied)
	got, err := s.GetJob(ctx, j.ID)
	require.NoError(t, err)
	assert.Equal(t, job.StatusCompleted, got.Status)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 2, got.Pages)

	stale.Reason = "autre"
	require.NoError(t, s.UpdateJob(ctx, stale))
	got, err = s.GetJob(ctx, j.ID)
	require.NoError(t, err)
	assert.Equal(t, "autre", got.Reason)
	assert.Equal(t, job.RenderDone, got.RenderStatus)
	assert.Equal(t, 2, got.Pages)
}

// Rafale d'écritures de pages pendant la suppression : la suppression réussit,
// sans dossier ni ligne restants (course Mkdir/Rename contre RemoveAll).
func TestDeleteJobDuringPageBurst(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	base := time.Now()
	for i := range 300 {
		j := newJob(fmt.Sprintf("J%d", i), "p", base.Add(time.Duration(i)))
		_, _, err := s.WriteRaw(j.ID, strings.NewReader("brut"), 0)
		require.NoError(t, err)
		require.NoError(t, s.InsertJob(ctx, j))
		for n := 1; n <= 20; n++ {
			require.NoError(t, s.WritePage(j.ID, n, strings.NewReader("p")))
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for n := 1; ; n++ {
				if s.WritePage(j.ID, n%30+1, strings.NewReader("png")) != nil {
					return
				}
			}
		}()
		require.NoError(t, s.DeleteJob(ctx, j.ID), "essai %d", i)
		<-done
		_, err = os.Stat(filepath.Join(s.dir, "jobs", j.ID))
		require.True(t, os.IsNotExist(err), "essai %d : dossier restant", i)
		_, err = s.GetJob(ctx, j.ID)
		require.ErrorIs(t, err, ErrNotFound)
	}
	// Même chose pour DeleteAllJobs.
	j := newJob("ALL", "p", base)
	_, _, err := s.WriteRaw(j.ID, strings.NewReader("brut"), 0)
	require.NoError(t, err)
	require.NoError(t, s.InsertJob(ctx, j))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := 1; ; n++ {
			if s.WritePage(j.ID, n%30+1, strings.NewReader("png")) != nil {
				return
			}
		}
	}()
	require.NoError(t, s.DeleteAllJobs(ctx))
	<-done
	_, err = os.Stat(filepath.Join(s.dir, "jobs", j.ID))
	require.True(t, os.IsNotExist(err))
}
func TestWritePageIfDiscards(t *testing.T) {
	s := newStore(t)
	const id = "J1"
	_, _, err := s.WriteRaw(id, strings.NewReader("brut"), 0)
	require.NoError(t, err)
	err = s.WritePageIf(id, 1, strings.NewReader("p"), func() bool { return false })
	require.ErrorIs(t, err, ErrDiscarded)
	_, err = s.OpenPage(id, 1)
	require.ErrorIs(t, err, ErrNotFound)
	entries, err := os.ReadDir(filepath.Join(s.dir, "tmp"))
	require.NoError(t, err)
	assert.Empty(t, entries, "aucun temporaire restant")
}

func TestOpenCleansStaleRenderTemp(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	stale := filepath.Join(dir, "tmp", "render-123.png")
	other := filepath.Join(dir, "tmp", "ipp-123")
	ghostDir := filepath.Join(dir, "tmp", "ghost-456")
	require.NoError(t, os.MkdirAll(ghostDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ghostDir, "p-00001.png"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(stale, []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o600))
	s, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	assert.NoFileExists(t, stale)
	assert.NoDirExists(t, ghostDir, "les dossiers de travail Ghostscript sont supprimés")
	assert.FileExists(t, other, "les temporaires IPP/LPD ne sont pas touchés")
}
