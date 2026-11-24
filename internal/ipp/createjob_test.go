package ipp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	// Le balayage a lieu à chaque requête : le travail abandonné est enregistré.
	out := sendDoc(t, e, id, true, "application/pdf", pdfBody)
	assert.Equal(t, goipp.Code(goipp.StatusErrorNotPossible), out.Code)
	assert.Empty(t, tmpFiles(t, e))
	j := onlyJob(t, e)
	assert.Equal(t, id, strconv.FormatInt(j.Number, 10))
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, int64(0), j.Size)
	assert.Equal(t, "Travail abandonné : dernier document jamais reçu après 0 octets", j.Reason)
	assert.Equal(t, "Multi", j.Attributes["job-name"])
}

func TestCreateJobExpiresKeepsDocuments(t *testing.T) {
	e := newEnv(t)
	e.srv.pendingTTL = 50 * time.Millisecond
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	time.Sleep(120 * time.Millisecond)
	e.srv.sweepPending()

	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, "AAA", rawOf(t, e, j))
	assert.Equal(t, "Travail abandonné : dernier document jamais reçu après 3 octets", j.Reason)
	assert.Equal(t, "ipp", j.Protocol)
	assert.Equal(t, "127.0.0.1", j.ClientAddr)
	assert.Equal(t, "application/pdf", j.DeclaredFormat)
	assert.Empty(t, tmpFiles(t, e))

	// Vu en IPP comme un travail interrompu (aborted).
	_, out := send(t, e.printerURL("bureau"), jobIDReq(goipp.OpGetJobAttributes, id), nil)
	require.NotNil(t, out)
	assert.Equal(t, "8", opAttr(out.Job, "job-state"))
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
	assert.Equal(t, job.StatusRejected, onlyJob(t, e).Status)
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

func TestNewServerRemovesStaleTempFiles(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.dataDir, "tmp")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ipp-77"), []byte("x"), 0o600))
	NewServer(e.printers, e.jobs, e.dataDir, 0, "h", 8631, slog.New(slog.DiscardHandler))
	assert.Empty(t, tmpFiles(t, e))
}

func TestMultipleOperationTimeOut(t *testing.T) {
	e := newEnv(t)
	_, out := send(t, e.printerURL("bureau"), newReq(goipp.OpGetPrinterAttributes, bureauURI), nil)
	require.NotNil(t, out)
	assert.Equal(t, "600", opAttr(out.Printer, "multiple-operation-time-out"))
	assert.Equal(t, "abort-job", opAttr(out.Printer, "multiple-operation-time-out-action"))
}

func TestSendDocumentCumulativeMaxSize(t *testing.T) {
	e := newEnvMax(t, 10)
	id := createJob(t, e)
	out := sendDoc(t, e, id, false, "application/octet-stream", "123456")
	assert.Equal(t, goipp.Code(goipp.StatusOk), out.Code)
	out = sendDoc(t, e, id, false, "application/octet-stream", "7890123456789")
	assert.Equal(t, goipp.Code(goipp.StatusErrorRequestEntity), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.True(t, j.Truncated)
	assert.Equal(t, "1234567890", rawOf(t, e, j))
	assert.Empty(t, tmpFiles(t, e))
}

// truncatedSend envoie un Send-Document dont le corps est plus court que Content-Length.
func truncatedSend(t *testing.T, e *testEnv, id string, last bool, sent string) *goipp.Message {
	t.Helper()
	m := jobIDReq(goipp.OpSendDocument, id)
	m.Operation.Add(goipp.MakeAttribute("document-format", goipp.TagMimeType, goipp.String("application/pdf")))
	m.Operation.Add(goipp.MakeAttribute("last-document", goipp.TagBoolean, goipp.Boolean(last)))
	hdr, err := m.EncodeBytes()
	require.NoError(t, err)
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	require.NoError(t, err)
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "POST /ipp/print/bureau HTTP/1.1\r\nHost: x\r\nContent-Type: application/ipp\r\nContent-Length: %d\r\n\r\n",
		len(hdr)+len(sent)+500)
	require.NoError(t, err)
	_, _ = conn.Write(hdr)
	_, _ = conn.Write([]byte(sent))
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	var out goipp.Message
	require.NoError(t, out.DecodeBytes(data))
	return &out
}

func TestSendDocumentTruncatedIntermediate(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	out := truncatedSend(t, e, id, false, "BBB")
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, "AAABBB", rawOf(t, e, j))
	assert.Contains(t, j.Reason, "Flux interrompu")
	assert.Empty(t, tmpFiles(t, e))
}

func TestSendDocumentTruncatedLast(t *testing.T) {
	e := newEnv(t)
	id := createJob(t, e)
	sendDoc(t, e, id, false, "application/pdf", "AAA")
	out := truncatedSend(t, e, id, true, "BBB")
	assert.Equal(t, goipp.Code(goipp.StatusErrorBadRequest), out.Code)
	j := onlyJob(t, e)
	assert.Equal(t, job.StatusRejected, j.Status)
	assert.Equal(t, "AAABBB", rawOf(t, e, j))
}

func TestGetJobsOrder(t *testing.T) {
	e := newEnv(t)
	e.setFault(t, printer.Fault{Type: printer.FaultPaused})
	_, out := send(t, e.printerURL("bureau"), printReq(bureauURI), strings.NewReader(pdfBody)) // 1 retenu
	require.NotNil(t, out)
	id2 := createJob(t, e)                                                                    // 2 en attente
	_, out = send(t, e.printerURL("bureau"), printReq(bureauURI), strings.NewReader(pdfBody)) // 3 retenu
	require.NotNil(t, out)

	ids := func(m *goipp.Message) []string {
		var r []string
		for _, g := range m.Groups {
			if g.Tag == goipp.TagJobGroup {
				r = append(r, opAttr(g.Attrs, "job-id"))
			}
		}
		return r
	}
	_, out = send(t, e.printerURL("bureau"), newReq(goipp.OpGetJobs, bureauURI), nil)
	assert.Equal(t, []string{"1", id2, "3"}, ids(out))

	m := newReq(goipp.OpGetJobs, bureauURI)
	m.Operation.Add(goipp.MakeAttribute("limit", goipp.TagInteger, goipp.Integer(2)))
	_, out = send(t, e.printerURL("bureau"), m, nil)
	assert.Equal(t, []string{"1", id2}, ids(out))
}

func TestSendDocumentIntermediateTooLargeDrained(t *testing.T) {
	e := newEnvMax(t, 10)
	id := createJob(t, e)
	m := jobIDReq(goipp.OpSendDocument, id)
	m.Operation.Add(goipp.MakeAttribute("document-format", goipp.TagMimeType, goipp.String("application/octet-stream")))
	m.Operation.Add(goipp.MakeAttribute("last-document", goipp.TagBoolean, goipp.Boolean(false)))
	hdr, err := m.EncodeBytes()
	require.NoError(t, err)
	big := strings.Repeat("x", 4<<20)
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	require.NoError(t, err)
	defer conn.Close()
	go func() {
		_, _ = fmt.Fprintf(conn, "POST /ipp/print/bureau HTTP/1.1\r\nHost: x\r\nContent-Type: application/ipp\r\nContent-Length: %d\r\n\r\n",
			len(hdr)+len(big))
		_, _ = conn.Write(hdr)
		_, _ = conn.Write([]byte(big))
	}()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, err)
	var out goipp.Message
	require.NoError(t, out.DecodeBytes(data))
	assert.Equal(t, goipp.Code(goipp.StatusErrorRequestEntity), out.Code)
	// Le reste du corps a été lu avant la réponse : la connexion reste réutilisable
	// (sinon net/http la ferme et le client peut recevoir un RST pendant son envoi).
	assert.False(t, resp.Close, "corps restant vidé avant la réponse")
	j := onlyJob(t, e)
	assert.True(t, j.Truncated)
	assert.Empty(t, tmpFiles(t, e))
}
