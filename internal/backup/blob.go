package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// keepDays is how long a backup lasts before the store deletes it.
const keepDays = 30

// Blob saves backups to a private Vercel Blob store. There is no Go SDK, so this makes the same request
// as version 3 of the JavaScript one.
type Blob struct {
	Token string
	// URL is only set by tests.
	URL string
}

func (b Blob) Save(ctx context.Context, data []byte) error {
	// Tokens look like vercel_blob_rw_<store>_<secret>.
	parts := strings.Split(b.Token, "_")
	if len(parts) < 5 {
		return errors.New("backups have no store: BLOB_READ_WRITE_TOKEN is missing or malformed")
	}
	base := b.URL
	if base == "" {
		base = "https://vercel.com/api/blob"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	name := "backups/stor-" + time.Now().UTC().Format("2006-01-02T150405Z") + ".tar.gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/?"+url.Values{"pathname": {name}}.Encode(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	for k, v := range map[string]string{
		"Authorization":          "Bearer " + b.Token,
		"X-Vercel-Blob-Store-Id": parts[3],
		"X-Api-Version":          "13",
		"X-Vercel-Blob-Access":   "private",
		"X-Content-Type":         "application/gzip",
		"X-Ttl-Days":             strconv.Itoa(keepDays),
	} {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("save backup: %s: %s", res.Status, body)
	}
	return nil
}
