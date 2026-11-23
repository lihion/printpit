package ipp

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenPrinting/goipp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/printer"
)

const bureauURI = "ipp://localhost:631/ipp/print/bureau"

// createJob envoie Create-Job et renvoie le job-id obtenu.
func createJob(t *testing.T, e *testEnv) string {
	t.Helper()
	m := newReq(goipp.OpCreateJob, bureauURI)
	m.Operation.Add(goipp.MakeAttribute("requesting-user-name", goipp.TagName, goipp.String("alice")))
	m.Operation.Add(goipp.MakeAttribute("job-name", goipp.TagName, goipp.String("Multi")))
	m.Job.Add(goipp.MakeAttribute("copies", goipp.TagInteger, goipp.Integer(3)))
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	require.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "3", opAttr(out.Job, "job-state"))
	assert.Equal(t, "none", opAttr(out.Job, "job-state-reasons"))
	id := opAttr(out.Job, "job-id")
	require.NotEmpty(t, id)
	return id
}

func jobIDReq(op goipp.Op, id string) *goipp.Message {
	m := newReq(op, bureauURI)
	m.Operation.Add(goipp.MakeAttribute("job-id", goipp.TagInteger, goipp.Integer(mustAtoi(id))))
	return m
}

func mustAtoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}

func sendDoc(t *testing.T, e *testEnv, id string, last bool, format, body string) *goipp.Message {
	t.Helper()
	m := jobIDReq(goipp.OpSendDocument, id)
	m.Operation.Add(goipp.MakeAttribute("document-format", goipp.TagMimeType, goipp.String(format)))
	m.Operation.Add(goipp.MakeAttribute("last-document", goipp.TagBoolean, goipp.Boolean(last)))
	_, out := send(t, e.printerURL("bureau"), m, strings.NewReader(body))
	require.NotNil(t, out)
	return out
}

func rawOf(t *testing.T, e *testEnv, j job.Job) string {
	t.Helper()
	rc, err := e.jobs.OpenRaw(j.ID)
	require.NoError(t, err)
	defer rc.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := rc.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return sb.String()
}

func tmpFiles(t *testing.T, e *testEnv) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(e.dataDir, "tmp", "ipp-*"))
	require.NoError(t, err)
	return m
}

func TestCreateJobSendDocument(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	out := sendDoc(t, e, id, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, id, opAttr(out.Job, "job-id"))
	assert.Equal(t, "9", opAttr(out.Job, "job-state"))

	j := onlyJob(t, e)
	assert.Equal(t, id, strconv.FormatInt(j.Number, 10))
	assert.Equal(t, "Multi", j.Attributes["job-name"])
	assert.Equal(t, "alice", j.Attributes["requesting-user-name"])
	assert.Equal(t, "application/pdf", j.DeclaredFormat)
	assert.Equal(t, pdfBody, rawOf(t, e, j))
}

func TestSendDocumentMultiple(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	out := sendDoc(t, e, id, false, "application/octet-stream", "AAA")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "3", opAttr(out.Job, "job-state"))
	_, n, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	assert.Equal(t, 0, n, "rien n'est ingéré avant last-document")

	out = sendDoc(t, e, id, true, "application/pdf", "BBB")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, "AAABBB", rawOf(t, e, j))
	assert.Equal(t, "application/pdf", j.DeclaredFormat)
}

func TestSendDocumentEmptyLast(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	out := sendDoc(t, e, id, true, "application/pdf", "")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "AAA", rawOf(t, e, onlyJob(t, e)))
}

func TestSendDocumentUnknownJob(t *testing.T) {
	e := newEnv(t)
	out := sendDoc(t, e, "999", true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotFound), out.Code)
}

func TestSendDocumentAfterIngest(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, true, "application/pdf", pdfBody)
	out := sendDoc(t, e, id, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotPossible), out.Code)
}

func TestCreateJobExpires(t *testing.T) {
	e := newEnv(t)
	e.srv.pendingTTL = 50 * time.Millisecond
	id := createJob(t, e)
	require.Len(t, tmpFiles(t, e), 1)
	time.Sleep(120 * time.Millisecond)
	out := sendDoc(t, e, id, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotFound), out.Code)
	assert.Empty(t, tmpFiles(t, e))
}

func TestRunSweepsExpired(t *testing.T) {
	e := newEnv(t)
	e.srv.pendingTTL = 30 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.srv.Run(ctx); close(done) }()
	createJob(t, e)
	require.Eventually(t, func() bool { return len(tmpFiles(t, e)) == 0 }, 2*time.Second, 10*time.Millisecond)
	cancel()
	<-done
}

func TestTempFileRemoved(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	require.Len(t, tmpFiles(t, e), 1)
	sendDoc(t, e, id, true, "application/pdf", "BBB")
	assert.Empty(t, tmpFiles(t, e))
}

func TestPendingJobVisible(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	_, out := send(t, e.printerURL("bureau"), jobIDReq(goipp.OpGetJobAttributes, id), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "3", opAttr(out.Job, "job-state"))
	assert.Equal(t, "none", opAttr(out.Job, "job-state-reasons"))

	_, out = send(t, e.printerURL("bureau"), newReq(goipp.OpGetJobs, bureauURI), nil)
	require.NotNil(t, out)
	var ids []string
	for _, g := range out.Groups {
		if g.Tag == goipp.TagJobGroup {
			ids = append(ids, opAttr(g.Attrs, "job-id"))
		}
	}
	assert.Equal(t, []string{id}, ids)
}

func TestCloseJob(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	_, out := send(t, e.printerURL("bureau"), jobIDReq(goipp.OpCloseJob, id), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "AAA", rawOf(t, e, onlyJob(t, e)))
	assert.Empty(t, tmpFiles(t, e))
}

func TestCloseJobEmpty(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	_, out := send(t, e.printerURL("bureau"), jobIDReq(goipp.OpCloseJob, id), nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, int64(0), j.Size)
}

func TestCancelMyJobs(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultPaused})
	// Deux travaux retenus (alice et bob), un travail créé (alice).
	for _, user := range []string{"alice", "bob"} {
		m := printReq(bureauURI)
		for i := range m.Operation {
			if m.Operation[i].Name == "requesting-user-name" {
				m.Operation[i] = goipp.MakeAttribute("requesting-user-name", goipp.TagName, goipp.String(user))
			}
		}
		_, out := send(t, e.printerURL("bureau"), m, strings.NewReader(pdfBody))
		require.NotNil(t, out)
		require.Equal(t, "4", opAttr(out.Job, "job-state"))
	}
	pendingID := createJob(t, e)
	require.Len(t, tmpFiles(t, e), 1)

	m := newReq(goipp.OpCancelMyJobs, bureauURI)
	m.Operation.Add(goipp.MakeAttribute("requesting-user-name", goipp.TagName, goipp.String("alice")))
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)

	list, _, err := e.jobs.List(context.Background(), job.Filter{})
	require.NoError(t, err)
	byUser := map[string]job.Status{}
	for _, j := range list {
		byUser[j.Attributes["requesting-user-name"]] = j.Status
	}
	assert.Equal(t, job.StatusCanceled, byUser["alice"])
	assert.Equal(t, job.StatusHeld, byUser["bob"])
	assert.Empty(t, tmpFiles(t, e))
	out2 := sendDoc(t, e, pendingID, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotFound), out2.Code)
}

func TestSendDocumentFaultConsumedOnce(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultReject, Once: true, IPPStatus: "server-error-busy"})
	id := createJob(t, e) // Create-Job ne consomme pas la panne
	p, _ := e.printers.Get("bureau")
	require.NotNil(t, p.Fault)

	out := sendDoc(t, e, id, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorBusy), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, int64(len(pdfBody)), j.Size)
	p, _ = e.printers.Get("bureau")
	assert.Nil(t, p.Fault)
}

func TestSendDocumentHeldFault(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultMediaEmpty})
	id := createJob(t, e)
	out := sendDoc(t, e, id, false, "application/pdf", "AAA")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	out = sendDoc(t, e, id, true, "application/pdf", "BBB")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	assert.Equal(t, "4", opAttr(out.Job, "job-state"))
	assert.Equal(t, job.StatusHeld, onlyJob(t, e).Status)
}

func TestSendDocumentGzipEmptyBody(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	m := jobIDReq(goipp.OpSendDocument, id)
	m.Operation.Add(goipp.MakeAttribute("compression", goipp.TagKeyword, goipp.String("gzip")))
	m.Operation.Add(goipp.MakeAttribute("last-document", goipp.TagBoolean, goipp.Boolean(true)))
	_, out := send(t, e.printerURL("bureau"), m, nil)
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorCompressionError), out.Code)
}

func TestSendDocumentMissingLastDocument(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	_, out := send(t, e.printerURL("bureau"), jobIDReq(goipp.OpSendDocument, id), strings.NewReader("x"))
	require.NotNil(t, out)
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
}

func TestRunRemovesStaleTempFiles(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.dataDir, "tmp")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ipp-77"), []byte("x"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.srv.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return len(tmpFiles(t, e)) == 0 }, 2*time.Second, 10*time.Millisecond)
	cancel()
	<-done
}
