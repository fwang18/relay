package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tencentyun/cos-go-sdk-v5"
)

const (
	banlvUploadMaxBytes = 20 * 1024 * 1024
	banlvUploadTTL      = 5 * time.Minute
)

var banlvRunIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type banlvUploadRequest struct {
	RunID     string `json:"run_id" binding:"required"`
	SizeBytes int64  `json:"size_bytes" binding:"required"`
}

// SignBanlvTaskRecordUpload issues a PUT URL scoped to one logged-in user's
// task record. The returned URL is a bearer credential and must not be logged.
func SignBanlvTaskRecordUpload(c *gin.Context) {
	var input banlvUploadRequest
	if err := c.ShouldBindJSON(&input); err != nil || !banlvRunIDPattern.MatchString(input.RunID) || input.SizeBytes < 1 || input.SizeBytes > banlvUploadMaxBytes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run_id or size_bytes (maximum 20 MiB)"})
		return
	}
	userID := c.GetInt("id")
	if userID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "login required"})
		return
	}
	bucket := os.Getenv("BANLV_TASK_RECORD_COS_BUCKET")
	secretID := os.Getenv("BANLV_TASK_RECORD_COS_SECRET_ID")
	secretKey := os.Getenv("BANLV_TASK_RECORD_COS_SECRET_KEY")
	if bucket == "" || secretID == "" || secretKey == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task record upload unavailable"})
		return
	}
	if !regexp.MustCompile(`^[a-z0-9-]+-[0-9]+$`).MatchString(bucket) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "task record upload unavailable"})
		return
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create upload URL"})
		return
	}
	now := time.Now().UTC()
	key := fmt.Sprintf("%d/%s/%s/%s.jsonl.gz", userID, now.Format("2006-01-02"), input.RunID, hex.EncodeToString(nonce[:]))
	putURL, err := signBanlvCOSPut(c.Request.Context(), bucket, secretID, secretKey, key, input.SizeBytes)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "could not create upload URL"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"upload_url": putURL,
		"method":     "PUT",
		"headers": gin.H{
			"Content-Type":                 "application/gzip",
			"Content-Length":               strconv.FormatInt(input.SizeBytes, 10),
			"x-cos-server-side-encryption": "AES256",
		},
		"object_key": key,
		"expires_at": now.Add(banlvUploadTTL).Format(time.RFC3339),
	})
}

func signBanlvCOSPut(ctx context.Context, bucket, secretID, secretKey, key string, size int64) (string, error) {
	bucketURL, err := url.Parse("https://" + bucket + ".cos.ap-guangzhou.myqcloud.com")
	if err != nil {
		return "", err
	}
	client := cos.NewClient(&cos.BaseURL{BucketURL: bucketURL}, &http.Client{})
	headers := http.Header{}
	headers.Set("Content-Type", "application/gzip")
	headers.Set("Content-Length", strconv.FormatInt(size, 10))
	headers.Set("x-cos-server-side-encryption", "AES256")
	signed, err := client.Object.GetPresignedURL(ctx, http.MethodPut, key, secretID, secretKey, banlvUploadTTL, &cos.PresignedURLOptions{Header: &headers})
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(signed.String(), "https://") {
		return "", fmt.Errorf("non-HTTPS upload URL")
	}
	return signed.String(), nil
}
