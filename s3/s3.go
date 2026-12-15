package s3

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/azuradara/bobr"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type Config struct {
	Endpoint  string
	Region    string
	AccessKey string
	SecretKey string
	Bucket    string
}

type Source struct {
	client *minio.Client
	bucket string
}

func New(conf Config) (*Source, error) {
	endpoint := conf.Endpoint

	endpointClean := strings.TrimPrefix(endpoint, "http://")
	endpointClean = strings.TrimPrefix(endpointClean, "https://")
	endpointClean = strings.TrimSuffix(endpointClean, "/")
	useSSL := strings.HasPrefix(endpoint, "https://")

	client, err := minio.New(endpointClean, &minio.Options{
		Creds:  credentials.NewStaticV4(conf.AccessKey, conf.SecretKey, ""),
		Secure: useSSL,
		Region: conf.Region,
	})
	if err != nil {
		return nil, err
	}

	return &Source{client: client, bucket: conf.Bucket}, nil
}

func (s *Source) Fetch(ctx context.Context, path string) (*bobr.Object, error) {
	obj, err := s.client.GetObject(
		ctx,
		s.bucket,
		strings.TrimLeft(path, "/"),
		minio.GetObjectOptions{},
	)
	if err != nil {
		return nil, err
	}

	stat, err := obj.Stat()
	if err != nil {
		_ = obj.Close()

		if isNotFound(err) {
			return nil, bobr.ErrNotFound
		}

		return nil, err
	}

	return &bobr.Object{
		Body:         obj,
		Size:         stat.Size,
		ContentType:  stat.ContentType,
		ETag:         stat.ETag,
		LastModified: stat.LastModified,
	}, nil
}

func isNotFound(err error) bool {
	var errResp minio.ErrorResponse
	if !errors.As(err, &errResp) {
		return false
	}

	return errResp.StatusCode == http.StatusNotFound ||
		errResp.Code == "NoSuchKey" ||
		errResp.Code == "NoSuchBucket"
}
