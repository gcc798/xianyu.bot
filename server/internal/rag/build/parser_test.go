package build

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRAGPipelineTikaParser(t *testing.T) {
	t.Run("extracts text from the configured parser", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodPut || request.Header.Get("Content-Type") != "application/pdf" || request.Header.Get("Content-Disposition") != "attachment; filename=rules.pdf" {
				t.Errorf("unexpected Tika request: method=%s content-type=%s disposition=%s", request.Method, request.Header.Get("Content-Type"), request.Header.Get("Content-Disposition"))
			}
			body, err := io.ReadAll(request.Body)
			if err != nil || string(body) != "pdf fixture" {
				t.Errorf("unexpected Tika request body: %q, error=%v", body, err)
			}
			writer.WriteHeader(http.StatusOK)
			_, err = writer.Write([]byte("解析后的知识内容"))
			if err != nil {
				t.Errorf("写入解析响应: %v", err)
			}
		}))
		defer server.Close()

		pipeline := RAGBuildPipeline{tikaURL: server.URL, httpClient: server.Client()}
		content, err := pipeline.parseWithTika(t.Context(), []byte("pdf fixture"), "application/pdf", "rules.pdf")
		require.NoError(t, err)
		require.Equal(t, "解析后的知识内容", content)
	})

	t.Run("does not accept parser failures as empty content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			http.Error(writer, "invalid document", http.StatusUnprocessableEntity)
		}))
		defer server.Close()

		pipeline := RAGBuildPipeline{tikaURL: server.URL, httpClient: server.Client()}
		_, err := pipeline.parseWithTika(t.Context(), []byte("invalid"), "application/pdf", "invalid.pdf")
		require.ErrorContains(t, err, "HTTP 422")
	})
}
