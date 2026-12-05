package main

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// job is one staged upload waiting to go to S3.
//
// TmpPath, not the bytes. Photos are up to 200 MB and several can be in
// flight at once, so holding them in memory would exhaust a Fargate task.
// The POST handler streams the multipart body straight to local disk
// (Fargate gives 20 GB of ephemeral storage) and passes only the path.
type job struct {
	AlbumID string
	PhotoID string
	TmpPath string
	S3Key   string
	Size    int64
}

type Uploader struct {
	store    *Store
	bucket   string
	region   string
	client   *s3.Client
	uploader *manager.Uploader
	jobs     chan job

	queued    atomic.Int64
	completed atomic.Int64
	failed    atomic.Int64
}

func NewUploader(ctx context.Context, store *Store, bucket, region string,
	workers, queueSize int) (*Uploader, error) {

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading aws config: %w", err)
	}
	client := s3.NewFromConfig(cfg)

	u := &Uploader{
		store:  store,
		bucket: bucket,
		region: region,
		client: client,
		// The managed uploader splits large objects into concurrent multipart
		// uploads. At 200 MB a single PutObject would be one long serial
		// stream; this is what keeps the completed-latency score reasonable
		// on the large-payload scenario.
		uploader: manager.NewUploader(client, func(m *manager.Uploader) {
			m.PartSize = 16 * 1024 * 1024 // 16 MB parts
			m.Concurrency = 4
		}),
		// A buffered channel, so the POST handler never blocks handing work
		// over. If it fills, the handler uploads inline rather than dropping
		// the photo — see Enqueue.
		jobs: make(chan job, queueSize),
	}

	for i := 0; i < workers; i++ {
		go u.run(i)
	}
	return u, nil
}

// Enqueue hands a staged file to the worker pool.
//
// Returns false if the queue is full. The caller then has a choice, and
// dropping the photo is not one of them: a photo accepted with 202 must
// eventually reach 'completed' or ChaosArena's poll times out at 30 s.
func (u *Uploader) Enqueue(j job) bool {
	select {
	case u.jobs <- j:
		u.queued.Add(1)
		return true
	default:
		return false
	}
}

func (u *Uploader) run(id int) {
	for j := range u.jobs {
		u.process(j)
	}
}

func (u *Uploader) process(j job) {
	// Always clean up the staged file, whatever happens. Without this a
	// failed upload leaks 200 MB of ephemeral storage per photo and the task
	// eventually runs out of disk.
	defer os.Remove(j.TmpPath)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if err := u.uploadFile(ctx, j); err != nil {
		logJSON(map[string]any{"msg": "upload failed", "photo_id": j.PhotoID,
			"err": err.Error()})
		u.failed.Add(1)
		// Mark it failed rather than leaving it processing forever: a client
		// polling the status endpoint gets a definite answer.
		_ = u.store.MarkFailed(ctx, j.AlbumID, j.PhotoID)
		return
	}

	url := u.PublicURL(j.S3Key)
	if err := u.store.MarkCompleted(ctx, j.AlbumID, j.PhotoID, url); err != nil {
		logJSON(map[string]any{"msg": "marking completed failed",
			"photo_id": j.PhotoID, "err": err.Error()})
		u.failed.Add(1)
		return
	}
	u.completed.Add(1)
}

func (u *Uploader) uploadFile(ctx context.Context, j job) error {
	f, err := os.Open(j.TmpPath)
	if err != nil {
		return fmt.Errorf("opening staged file: %w", err)
	}
	defer f.Close()

	_, err = u.uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket: aws.String(u.bucket),
		Key:    aws.String(j.S3Key),
		Body:   f,
		// The contract requires the url to return 200 to an external fetcher.
		// A bucket policy grants public read; the content type keeps browsers
		// and the test harness happy.
		ContentType: aws.String("application/octet-stream"),
	})
	return err
}

// UploadInline uploads on the caller's goroutine, for when the queue is full.
// Slower for that one request, but the photo is never lost.
func (u *Uploader) UploadInline(ctx context.Context, j job) error {
	defer os.Remove(j.TmpPath)

	if err := u.uploadFile(ctx, j); err != nil {
		_ = u.store.MarkFailed(ctx, j.AlbumID, j.PhotoID)
		return err
	}
	return u.store.MarkCompleted(ctx, j.AlbumID, j.PhotoID, u.PublicURL(j.S3Key))
}

// PublicURL is the virtual-hosted-style S3 URL. Permanent, unlike a presigned
// URL which would expire mid-run, and not behind a CDN — a cached object
// would keep returning 200 after a DELETE, which the contract forbids.
func (u *Uploader) PublicURL(key string) string {
	return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", u.bucket, u.region, key)
}

// DeleteObject removes a file from S3. Called on the DELETE path, which must
// complete within 5 seconds and must never return 5xx.
func (u *Uploader) DeleteObject(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	_, err := u.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(u.bucket),
		Key:    aws.String(key),
	})
	return err
}

func (u *Uploader) Stats() map[string]any {
	return map[string]any{
		"queued":     u.queued.Load(),
		"completed":  u.completed.Load(),
		"failed":     u.failed.Load(),
		"queue_len":  len(u.jobs),
		"queue_cap":  cap(u.jobs),
	}
}
