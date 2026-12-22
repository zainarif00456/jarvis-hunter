package camera

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
)

func fakeZip(t *testing.T) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("ffmpeg-x/bin/" + binName())
	w.Write([]byte("#!/bin/sh\necho fake\n"))
	zw.Close()
	return b.Bytes()
}

func TestFetchFFmpegVerifiesChecksum(t *testing.T) {
	data := fakeZip(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	defer srv.Close()
	sum := sha256.Sum256(data)
	key := runtime.GOOS + "/" + runtime.GOARCH
	pin := Pin{URL: strings.Replace(srv.URL, "http://127.0.0.1", "http://127.0.0.1", 1), SHA256: hex.EncodeToString(sum[:]), Member: "/bin/" + binName()}
	dir := t.TempDir()

	p, err := FetchFFmpeg(context.Background(), dir, map[string]Pin{key: pin})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p); err != nil || st.Size() == 0 {
		t.Fatalf("not installed: %v", err)
	}

	bad := pin
	bad.SHA256 = strings.Repeat("0", 64)
	dir2 := t.TempDir()
	if _, err := FetchFFmpeg(context.Background(), dir2, map[string]Pin{key: bad}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("wrong checksum must be refused, got %v", err)
	}
	if _, err := os.Stat(dir2 + "/bin/" + binName()); err == nil {
		t.Fatal("nothing may be installed on a checksum failure")
	}
	if _, err := FetchFFmpeg(context.Background(), t.TempDir(), nil); err == nil {
		t.Fatal("no pin must be an error with advice")
	}
}
