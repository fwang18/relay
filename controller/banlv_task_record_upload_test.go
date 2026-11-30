package controller

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tencentyun/cos-go-sdk-v5"
)

func TestSignBanlvCOSPutScopesMethodPathAndHeaders(t *testing.T) {
	got, err := signBanlvCOSPut(context.Background(), "test-1234567890", "test-id", "test-key", "42/2026-11-30/run_1/random.jsonl.gz", 123)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "test-1234567890.cos.ap-guangzhou.myqcloud.com" || u.EscapedPath() != "/42/2026-11-30/run_1/random.jsonl.gz" {
		t.Fatalf("wrong COS target: %s", u.Redacted())
	}
	query := u.Query()
	if query.Get("q-ak") != "test-id" || query.Get("q-signature") == "" {
		t.Fatal("missing authorization parameters")
	}
	if !strings.Contains(query.Get("q-header-list"), "x-cos-server-side-encryption") || !strings.Contains(query.Get("q-header-list"), "content-type") || !strings.Contains(query.Get("q-header-list"), "content-length") {
		t.Fatalf("required PUT headers not signed: %q", query.Get("q-header-list"))
	}
}

func TestSignBanlvCOSPutLive(t *testing.T) {
	bucket, id, key := os.Getenv("BANLV_TASK_RECORD_COS_BUCKET"), os.Getenv("BANLV_TASK_RECORD_COS_SECRET_ID"), os.Getenv("BANLV_TASK_RECORD_COS_SECRET_KEY")
	if bucket == "" || id == "" || key == "" {
		t.Skip("live COS credentials not provided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	objectKey := "integration-test/" + time.Now().UTC().Format("2006-01-02") + "/signed-put.jsonl.gz"
	body := []byte("signed upload verification")
	putURL, err := signBanlvCOSPut(ctx, bucket, id, key, objectKey, int64(len(body)))
	if err != nil {
		t.Fatal("signing failed")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cos-server-side-encryption", "AES256")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("signed PUT request failed")
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed PUT returned HTTP %d", resp.StatusCode)
	}
	bucketURL, _ := url.Parse("https://" + bucket + ".cos.ap-guangzhou.myqcloud.com")
	client := cos.NewClient(&cos.BaseURL{BucketURL: bucketURL}, &http.Client{Transport: &cos.AuthorizationTransport{SecretID: id, SecretKey: key}})
	defer client.Object.Delete(context.Background(), objectKey)
	getResp, err := client.Object.Get(ctx, objectKey, nil)
	if err != nil {
		t.Fatal("private GET failed")
	}
	got, err := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if err != nil || !bytes.Equal(got, body) || getResp.Header.Get("x-cos-server-side-encryption") != "AES256" {
		t.Fatal("uploaded object content or encryption did not match")
	}
	publicResp, err := http.Get(bucketURL.String() + "/" + objectKey)
	if err != nil {
		t.Fatal("anonymous GET failed")
	}
	io.Copy(io.Discard, publicResp.Body)
	publicResp.Body.Close()
	if publicResp.StatusCode != http.StatusForbidden {
		t.Fatalf("private object returned anonymous HTTP %d", publicResp.StatusCode)
	}
}
