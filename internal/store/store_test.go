package store

import (
	"fmt"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newJob(id, slug string, at time.Time) job.Job {
	return job.Job{
		ID:          id,
		PrinterSlug: slug,
		Protocol:    "raw",
		Language:    printer.LangZPL,
		Status:      job.StatusCompleted,
		ReceivedAt:  at,
	}
}

func TestPrinterRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	p := printer.Printer{Slug: "b", Name: "B", Languages: []printer.Language{printer.LangZPL}}
	require.NoError(t, s.SavePrinter(ctx, p))
	require.NoError(t, s.SavePrinter(ctx, printer.Printer{Slug: "a", Name: "A"}))

	got, err := s.GetPrinter(ctx, "b")
	require.NoError(t, err)
	require.Equal(t, p, got)

	// upsert
	p.Name = "B2"
	require.NoError(t, s.SavePrinter(ctx, p))
	got, _ = s.GetPrinter(ctx, "b")
	require.Equal(t, "B2", got.Name)

	list, err := s.ListPrinters(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, "a", list[0].Slug)
	require.Equal(t, "b", list[1].Slug)

	require.NoError(t, s.DeletePrinter(ctx, "b"))
	_, err = s.GetPrinter(ctx, "b")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.DeletePrinter(ctx, "b"), ErrNotFound)
}

func TestWriteRawTruncates(t *testing.T) {
	s := newStore(t)
	r := strings.NewReader("0123456789")
	size, truncated, err := s.WriteRaw("J1", r, 4)
	require.NoError(t, err)
	require.EqualValues(t, 4, size)
	require.True(t, truncated)
	require.Zero(t, r.Len(), "le lecteur doit être entièrement consommé")

	fi, err := os.Stat(filepath.Join(s.dir, "jobs", "J1", "raw"))
	require.NoError(t, err)
	require.EqualValues(t, 4, fi.Size())

	size, truncated, err = s.WriteRaw("J2", strings.NewReader("abcd"), 4)
	require.NoError(t, err)
	require.EqualValues(t, 4, size)
	require.False(t, truncated)
}

func TestInvalidIDRejected(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, id := range []string{"", "../x", "a/b", "a.b", strings.Repeat("a", 65)} {
		_, _, err := s.WriteRaw(id, strings.NewReader("x"), 10)
		require.Error(t, err, id)
		_, err = s.OpenRaw(id)
		require.Error(t, err, id)
		require.Error(t, s.DeleteJob(ctx, id), id)
	}
}

func TestJobRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	done := now.Add(time.Second)
	j := newJob("J1", "p", now)
	j.Attributes = map[string]string{"k": "v"}
	require.NoError(t, s.InsertJob(ctx, j))

	j.Status = job.StatusHeld
	j.CompletedAt = &done
	require.NoError(t, s.UpdateJob(ctx, j))
	got, err := s.GetJob(ctx, "J1")
	require.NoError(t, err)
	require.Equal(t, j.Status, got.Status)
	require.True(t, done.Equal(*got.CompletedAt))

	_, err = s.GetJob(ctx, "nope")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.UpdateJob(ctx, newJob("nope", "p", now)), ErrNotFound)
}

func TestListJobsFilterAndOrder(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	base := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, s.InsertJob(ctx, newJob("A", "p1", base)))
	require.NoError(t, s.InsertJob(ctx, newJob("B", "p2", base.Add(time.Minute))))
	require.NoError(t, s.InsertJob(ctx, newJob("C", "p1", base.Add(2*time.Minute))))

	all, total, err := s.ListJobs(ctx, job.Filter{})
	require.NoError(t, err)
	require.Equal(t, 3, total)
	require.Equal(t, []string{"C", "B", "A"}, ids(all))

	got, total, err := s.ListJobs(ctx, job.Filter{Printer: "p1"})
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Equal(t, []string{"C", "A"}, ids(got))

	got, total, err = s.ListJobs(ctx, job.Filter{Limit: 1, Offset: 1})
	require.NoError(t, err)
	require.Equal(t, 3, total)
	require.Equal(t, []string{"B"}, ids(got))

	got, _, err = s.ListJobs(ctx, job.Filter{Since: base.Add(time.Minute)})
	require.NoError(t, err)
	require.Equal(t, []string{"C", "B"}, ids(got))

	got, _, err = s.ListJobs(ctx, job.Filter{Status: job.StatusRejected})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestJobsFilterProtocol(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	base := time.Now().UTC().Add(-time.Hour)
	for i, proto := range []string{"raw", "ipp", "ipps", "lpd", "ipp"} {
		j := newJob(fmt.Sprintf("J%d", i), "p", base.Add(time.Duration(i)*time.Minute))
		j.Protocol = proto
		require.NoError(t, s.InsertJob(ctx, j))
	}

	got, total, err := s.ListJobs(ctx, job.Filter{Protocol: "ipp"})
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Equal(t, []string{"J4", "J1"}, ids(got))

	got, total, err = s.ListJobs(ctx, job.Filter{Protocol: "lpd"})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Equal(t, []string{"J3"}, ids(got))

	got, total, err = s.ListJobs(ctx, job.Filter{})
	require.NoError(t, err)
	require.Equal(t, 5, total)
	require.Len(t, got, 5)
}

func ids(js []job.Job) []string {
	out := make([]string, 0, len(js))
	for _, j := range js {
		out = append(out, j.ID)
	}
	return out
}

func TestDeleteJobRemovesBlob(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, _, err := s.WriteRaw("J1", strings.NewReader("data"), 100)
	require.NoError(t, err)
	require.NoError(t, s.InsertJob(ctx, newJob("J1", "p", time.Now())))

	rc, err := s.OpenRaw("J1")
	require.NoError(t, err)
	require.NoError(t, rc.Close())

	require.NoError(t, s.DeleteJob(ctx, "J1"))
	_, err = os.Stat(filepath.Join(s.dir, "jobs", "J1"))
	require.True(t, os.IsNotExist(err))
	_, err = s.GetJob(ctx, "J1")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.OpenRaw("J1")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.DeleteJob(ctx, "J1"), ErrNotFound)
}

func TestDeleteAllJobs(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, _, _ = s.WriteRaw("J1", strings.NewReader("x"), 10)
	require.NoError(t, s.InsertJob(ctx, newJob("J1", "p", time.Now())))
	require.NoError(t, s.DeleteAllJobs(ctx))
	_, total, _ := s.ListJobs(ctx, job.Filter{})
	require.Zero(t, total)
	_, err := os.Stat(filepath.Join(s.dir, "jobs", "J1"))
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(s.dir, "jobs"))
	require.NoError(t, err, "le répertoire jobs/ doit subsister")
}

func TestPurge(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	seed := func(s *Store) {
		for i, id := range []string{"J1", "J2", "J3", "J4", "J5"} {
			// J1 le plus ancien (200 min), J5 le plus récent (40 min)
			at := now.Add(-time.Duration(5-i) * 40 * time.Minute)
			_, _, err := s.WriteRaw(id, strings.NewReader("x"), 10)
			require.NoError(t, err)
			require.NoError(t, s.InsertJob(ctx, newJob(id, "p", at)))
		}
	}

	t.Run("maxJobs", func(t *testing.T) {
		s := newStore(t)
		seed(s)
		n, err := s.Purge(ctx, 3, 0, now)
		require.NoError(t, err)
		require.Equal(t, 2, n)
		got, _, _ := s.ListJobs(ctx, job.Filter{})
		require.Equal(t, []string{"J5", "J4", "J3"}, ids(got))
		_, err = os.Stat(filepath.Join(s.dir, "jobs", "J1"))
		require.True(t, os.IsNotExist(err))
	})

	t.Run("maxAge", func(t *testing.T) {
		s := newStore(t)
		seed(s) // âges : 200, 160, 120, 80, 40 min
		n, err := s.Purge(ctx, 0, time.Hour, now)
		require.NoError(t, err)
		require.Equal(t, 4, n)
		got, _, _ := s.ListJobs(ctx, job.Filter{})
		require.Equal(t, []string{"J5"}, ids(got))
	})

	t.Run("sans limite", func(t *testing.T) {
		s := newStore(t)
		seed(s)
		n, err := s.Purge(ctx, 0, 0, now)
		require.NoError(t, err)
		require.Zero(t, n)
	})
}

func TestDeleteJobsCountsOnlyRealDeletions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	require.NoError(t, s.InsertJob(ctx, newJob("J1", "p", time.Now())))
	// "GONE" a disparu entre-temps : il ne doit pas être compté.
	n, err := s.deleteJobs(ctx, []string{"GONE", "J1"})
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestDeleteJobKeepsRowWhenBlobRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("les permissions ne s'appliquent pas à root")
	}
	ctx := context.Background()
	s := newStore(t)
	for _, id := range []string{"J1", "J2"} {
		_, _, err := s.WriteRaw(id, strings.NewReader("x"), 10)
		require.NoError(t, err)
		require.NoError(t, s.InsertJob(ctx, newJob(id, "p", time.Now())))
	}
	// Répertoire non modifiable : la suppression de J1/raw échoue.
	dir := filepath.Join(s.dir, "jobs", "J1")
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	err := s.DeleteJob(ctx, "J1")
	require.Error(t, err)
	_, err = s.GetJob(ctx, "J1")
	require.NoError(t, err, "la ligne doit subsister pour qu'une purge réessaie")

	// Purge : continue malgré l'échec sur J1, supprime J2, renvoie l'erreur.
	n, err := s.deleteJobs(ctx, []string{"J1", "J2"})
	require.Error(t, err)
	require.Equal(t, 1, n)
	_, err = s.GetJob(ctx, "J2")
	require.ErrorIs(t, err, ErrNotFound)
}

// Un blob écrit mais pas encore enregistré (réception Raw en cours) survit à « tout supprimer ».
func TestDeleteAllJobsKeepsInFlightBlob(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, _, err := s.WriteRaw("OLD", strings.NewReader("ancien"), 100)
	require.NoError(t, err)
	require.NoError(t, s.InsertJob(ctx, newJob("OLD", "p", time.Now())))
	_, _, err = s.WriteRaw("NEW", strings.NewReader("en cours"), 100)
	require.NoError(t, err)

	require.NoError(t, s.DeleteAllJobs(ctx))

	_, err = s.OpenRaw("OLD")
	require.ErrorIs(t, err, ErrNotFound)
	rc, err := s.OpenRaw("NEW")
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	require.NoError(t, s.InsertJob(ctx, newJob("NEW", "p", time.Now())))
}

func TestMigration2NumbersExistingJobs(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "jobs"), 0o755))
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "printpit.db"))
	require.NoError(t, err)
	_, err = db.Exec(migrations[0])
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL); INSERT INTO schema_version VALUES (1)`)
	require.NoError(t, err)
	for _, id := range []string{"A1", "B2"} {
		_, err = db.Exec(`INSERT INTO jobs (id, printer, status, language, received_at, data) VALUES (?, 'p', 'completed', 'zpl', 1, '{"id":"`+id+`"}')`, id)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())

	s, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	a, err := s.GetJob(ctx, "A1")
	require.NoError(t, err)
	b, err := s.GetJob(ctx, "B2")
	require.NoError(t, err)
	require.EqualValues(t, 1, a.Number)
	require.EqualValues(t, 2, b.Number)
	max, err := s.MaxNumber(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, max)
}

func TestGetJobByNumber(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	max, err := s.MaxNumber(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 0, max)

	j := newJob("J1", "p", time.Now())
	j.Number = 7
	require.NoError(t, s.InsertJob(ctx, j))
	got, err := s.GetJobByNumber(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, "J1", got.ID)
	require.EqualValues(t, 7, got.Number)

	list, _, err := s.ListJobs(ctx, job.Filter{})
	require.NoError(t, err)
	require.EqualValues(t, 7, list[0].Number)

	_, err = s.GetJobByNumber(ctx, 8)
	require.ErrorIs(t, err, ErrNotFound)

	dup := newJob("J2", "p", time.Now())
	dup.Number = 7
	require.Error(t, s.InsertJob(ctx, dup))
}

func TestUpdateJobKeepsNumber(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	j := newJob("J1", "p", time.Now())
	j.Number = 5
	require.NoError(t, s.InsertJob(ctx, j))
	j.Number = 0
	j.Status = job.StatusHeld
	require.NoError(t, s.UpdateJob(ctx, j))
	got, err := s.GetJobByNumber(ctx, 5)
	require.NoError(t, err)
	require.Equal(t, job.StatusHeld, got.Status)
}

// failAfter rend data puis l'erreur err.
type failAfter struct {
	data string
	err  error
}

func (f *failAfter) Read(p []byte) (int, error) {
	if f.data == "" {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestWriteRawReadErrorKeepsPartial(t *testing.T) {
	s := newStore(t)
	cause := errors.New("coupure")
	size, _, err := s.WriteRaw("J1", &failAfter{data: "abc", err: cause}, 100)
	require.ErrorIs(t, err, cause)
	require.Equal(t, int64(3), size)
	rc, err := s.OpenRaw("J1")
	require.NoError(t, err)
	data, _ := io.ReadAll(rc)
	_ = rc.Close()
	require.Equal(t, "abc", string(data))
	require.NoError(t, s.RemoveRaw("J1"))
	_, err = s.OpenRaw("J1")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestUpdateJobIfStatus(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	j := newJob("J1", "p", time.Now())
	j.Status = job.StatusHeld
	require.NoError(t, s.InsertJob(ctx, j))
	j.Status = job.StatusCanceled
	applied, err := s.UpdateJobIfStatus(ctx, j, job.StatusHeld)
	require.NoError(t, err)
	require.True(t, applied)
	j.Status = job.StatusCompleted
	applied, err = s.UpdateJobIfStatus(ctx, j, job.StatusHeld)
	require.NoError(t, err)
	require.False(t, applied)
	got, err := s.GetJob(ctx, "J1")
	require.NoError(t, err)
	require.Equal(t, job.StatusCanceled, got.Status)
}
