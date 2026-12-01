package infra

import (
	"errors"
	"net/url"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// NewObjectStore 根据统一配置创建可选 RustFS 客户端；未配置 endpoint 时返回 nil 客户端。
func NewObjectStore(settings config.ObjectStore) (*minio.Client, string, error) {
	endpoint := strings.TrimSpace(settings.Endpoint)
	accessKey := strings.TrimSpace(settings.AccessKey)
	secretKey := strings.TrimSpace(settings.SecretKey)
	bucket := strings.TrimSpace(settings.Bucket)
	if endpoint == "" && accessKey == "" && secretKey == "" {
		return nil, bucket, nil
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || accessKey == "" || secretKey == "" {
		return nil, "", errors.New("RustFS 配置不完整")
	}
	client, err := minio.New(parsed.Host, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Secure: parsed.Scheme == "https"})
	if err != nil {
		return nil, "", err
	}
	return client, bucket, nil
}
