package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // 注册 GIF 解码器，供图片尺寸校验使用。
	_ "image/jpeg" // 注册 JPEG 解码器，供图片尺寸校验使用。
	_ "image/png"  // 注册 PNG 解码器，供图片尺寸校验使用。
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/model"
	_ "golang.org/x/image/webp" // 注册 WebP 解码器，供图片尺寸校验使用。
	"gorm.io/gorm"
)

// publishImageUploadURL 是闲鱼商品图片上传入口。
const publishImageUploadURL = "https://stream-upload.goofish.com/api/upload.api?floderId=0&appkey=fleamarket&_input_charset=utf-8"

// reuploadPublishImages 下载并重新上传 payload 中的远端商品图片。
func reuploadPublishImages(ctx context.Context, db *gorm.DB, ownerID, accountID uint, payload map[string]any) error {
	if _, err := ownedAccount(ctx, db, ownerID, accountID); err != nil {
		return err
	}
	images, ok := payload["imageInfoDOList"].([]any)
	if !ok || len(images) == 0 {
		return errors.New("续售发布快照缺少图片")
	}
	var credential model.Credential
	if err := db.WithContext(ctx).Where("account_id = ?", accountID).First(&credential).Error; err != nil {
		return err
	}
	cookie, err := decryptCredential(db, credential.CookieCiphertext, credentialAAD(accountID, "cookie"))
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 90 * time.Second}
	for index, raw := range images {
		item, ok := raw.(map[string]any)
		if !ok || fmt.Sprint(item["type"]) != "0" {
			continue
		}
		source := strings.TrimSpace(fmt.Sprint(item["url"]))
		content, name, err := downloadPublishImage(ctx, client, source)
		if err != nil {
			return fmt.Errorf("准备第 %d 张续售图片: %w", index+1, err)
		}
		uploaded, err := uploadPublishImageContent(ctx, client, publishImageUploadURL, cookie, content, name)
		if err != nil {
			return fmt.Errorf("上传第 %d 张续售图片: %w", index+1, err)
		}
		uploaded["major"] = index == 0
		images[index] = uploaded
	}
	payload["imageInfoDOList"] = images
	return nil
}

// downloadPublishImage 仅从可信闲鱼或阿里域名下载不超过 15MB 的图片。
func downloadPublishImage(ctx context.Context, client *http.Client, source string) ([]byte, string, error) {
	target, err := url.Parse(source)
	if err == nil && target.Scheme == "http" && allowedPublishImageHost(target.Hostname()) {
		target.Scheme = "https"
	}
	if err != nil || target.Scheme != "https" || !allowedPublishImageHost(target.Hostname()) {
		return nil, "", errors.New("图片必须来自闲鱼或阿里图片域名的 HTTPS 地址")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Accept", "image/jpeg,image/png,image/*;q=0.8")
	request.Header.Set("Referer", "https://www.goofish.com/")
	request.Header.Set("User-Agent", webBrowserUA)
	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("图片下载 HTTP 状态 %d", response.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, (15<<20)+1))
	if err != nil {
		return nil, "", err
	}
	if len(content) == 0 || len(content) > 15<<20 {
		return nil, "", errors.New("图片为空或超过 15MB")
	}
	name := path.Base(target.Path)
	if name == "." || name == "/" || name == "" {
		name = "publish-image.jpg"
	}
	return content, name, nil
}

// allowedPublishImageHost 判断图片主机是否属于允许的闲鱼或阿里域名。
func allowedPublishImageHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, suffix := range []string{"alicdn.com", "goofish.com", "tbcdn.cn", "taobaocdn.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// uploadPublishImageContent 校验图片尺寸并上传，返回闲鱼发布协议的图片对象。
func uploadPublishImageContent(ctx context.Context, client *http.Client, endpoint, cookie string, content []byte, name string) (map[string]any, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(content))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return nil, errors.New("图片格式无法识别")
	}
	name = "publish-image." + format
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Accept", "*/*")
	request.Header.Set("Cookie", cookie)
	request.Header.Set("Origin", "https://seller.goofish.com")
	request.Header.Set("Referer", "https://seller.goofish.com/?site=COMMONPRO")
	request.Header.Set("User-Agent", webBrowserUA)
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errMTopTransport, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errMTopTransport, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("闲鱼图片上传 HTTP 状态 %d", response.StatusCode)
	}
	var result struct {
		Success bool `json:"success"` // Success 表示上传已被闲鱼接受。
		Object  struct {
			URL string `json:"url"` // URL 是上传后的图片地址。
			Pix string `json:"pix"` // Pix 是服务端识别的宽高文本。
		} `json:"object"` // Object 包含上传后的图片元数据。
	}
	if json.Unmarshal(raw, &result) != nil || !result.Success || strings.TrimSpace(result.Object.URL) == "" {
		return nil, errors.New("闲鱼图片上传未返回有效地址")
	}
	width, height := config.Width, config.Height
	if _, scanErr := fmt.Sscanf(strings.ToLower(result.Object.Pix), "%dx%d", &width, &height); scanErr != nil {
		width, height = config.Width, config.Height
	}
	return map[string]any{
		"extraInfo": map[string]string{"isH": "false", "isT": "false", "raw": "false"},
		"isQrCode":  false, "url": result.Object.URL, "heightSize": height, "widthSize": width,
		"major": false, "type": 0, "status": "done",
	}, nil
}
