package camera

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jarvis-support/host/internal/config"
)

// Pin is one known-good ffmpeg download. The checksum is checked before anything is kept, so a
// changed or tampered file is refused rather than run.
type Pin struct {
	URL    string
	SHA256 string
	Member string // file inside the zip (matched by suffix)
}

// Pins are the downloads Jarvis may fetch. Linux is left to the package manager.
// To change a pin, download the file, hash it, and update both fields here.
var Pins = map[string]Pin{
	"darwin/arm64": {
		URL:    "https://ffmpeg.martin-riedl.de/download/macos/arm64/1795207104_9.1/ffmpeg.zip",
		SHA256: "1f66e9a690a7f1c9e60b012379f8869c11818d1797f45b21dbb2f2564ba61ae1", Member: "ffmpeg"},
	"darwin/amd64": {
		URL:    "https://ffmpeg.martin-riedl.de/download/macos/amd64/1795212433_9.1/ffmpeg.zip",
		SHA256: "35b3d82cccc2c1d644d49d15f5e57eb913a08ef68f798042c90eecec62c51f1e", Member: "ffmpeg"},
	"windows/amd64": {
		URL:    "https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-12-22-12-44/ffmpeg-n8.1.4-43-gfc652537fd-win64-gpl-8.1.zip",
		SHA256: "e0611ff845b475241e7a56532984a27f2ef43052e8c09dfae3fe18fe6b11e2c9", Member: "/bin/ffmpeg.exe"},
	"windows/arm64": {
		URL:    "https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-12-22-12-44/ffmpeg-n8.1.4-43-gfc652537fd-winarm64-gpl-8.1.zip",
		SHA256: "27ee94be1bdfb64138134e32cc40b7e2b1bf43d30b8ac7dd6e2e7053fe842678", Member: "/bin/ffmpeg.exe"},
}

func binName() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

// FetchFFmpeg downloads the pinned ffmpeg for this OS into <dir>/bin and returns its path.
func FetchFFmpeg(ctx context.Context, dir string, pins map[string]Pin) (string, error) {
	key := runtime.GOOS + "/" + runtime.GOARCH
	pin, ok := pins[key]
	if !ok {
		return "", fmt.Errorf("no ffmpeg download is pinned for %s: install it with your package manager (Linux: apt/dnf install ffmpeg)", key)
	}
	if !strings.HasPrefix(pin.URL, "https://") && !strings.HasPrefix(pin.URL, "http://127.0.0.1") {
		return "", errors.New("ffmpeg must come from https")
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(bin, "ffmpeg-dl-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pin.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the download server answered %s", resp.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		return "", err
	}
	tmp.Close()
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, pin.SHA256) {
		return "", fmt.Errorf("checksum mismatch (got %s): nothing was installed", got)
	}
	zr, err := zip.OpenReader(tmp.Name())
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !(f.Name == pin.Member || strings.HasSuffix(f.Name, pin.Member)) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		out := filepath.Join(bin, binName())
		part := out + ".part"
		w, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			rc.Close()
			return "", err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(part)
			return "", err
		}
		if err := os.Rename(part, out); err != nil {
			return "", err
		}
		return out, nil
	}
	return "", errors.New("the download did not contain ffmpeg")
}

// configBin is the folder FetchFFmpeg installs into, searched by FFmpeg().
func configBin() string {
	d, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "bin", binName())
}
