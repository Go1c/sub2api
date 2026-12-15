package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestDetectOpenAIImageResultSize(t *testing.T) {
	pngEncoded := encodeOpenAIImageTestPNG(t, 1672, 941)
	jpegEncoded := encodeOpenAIImageTestJPEG(t, 640, 360)
	webpVP8XEncoded := encodeOpenAIImageTestWebPVP8X(1920, 1080)
	webpVP8Encoded := encodeOpenAIImageTestWebPVP8(1280, 720)
	webpVP8LEncoded := encodeOpenAIImageTestWebPVP8L(640, 480)

	require.Equal(t, "1672x941", detectOpenAIImageResultSize(pngEncoded))
	require.Equal(t, "1672x941", detectOpenAIImageResultSize(strings.TrimRight(pngEncoded, "=")))
	require.Equal(t, "1672x941", detectOpenAIImageResultSize("data:image/png;base64,"+pngEncoded))
	require.Equal(t, "640x360", detectOpenAIImageResultSize(jpegEncoded))
	require.Equal(t, "1920x1080", detectOpenAIImageResultSize(webpVP8XEncoded))
	require.Equal(t, "1280x720", detectOpenAIImageResultSize(webpVP8Encoded))
	require.Equal(t, "640x480", detectOpenAIImageResultSize(webpVP8LEncoded))
	require.Empty(t, detectOpenAIImageResultSize("data:image/png;base64"))
	require.Empty(t, detectOpenAIImageResultSize("not-image-data"))
}

func TestOpenAIGatewayServiceForwardImages_OAuthUsesDecodedOutputDimensions(t *testing.T) {
	run := runOpenAIOAuthImageActualSizeTest(t, false)

	require.Equal(t, "3840x2160", gjson.GetBytes(run.upstream.lastBody, "tools.0.size").String())
	require.Equal(t, "low", gjson.GetBytes(run.upstream.lastBody, "tools.0.quality").String())
	require.Equal(t, "1672x941", gjson.Get(run.recorder.Body.String(), "size").String())
	require.Equal(t, "auto", gjson.Get(run.recorder.Body.String(), "quality").String())
	require.Equal(t, []string{"1672x941"}, run.result.ImageOutputSizes)

	ApplyOpenAIImageBillingResolution(run.result)
	require.Equal(t, ImageBillingSize2K, run.result.ImageSize)
	require.Equal(t, "1672x941", run.result.ImageOutputSize)
	require.Equal(t, ImageSizeSourceOutput, run.result.ImageSizeSource)
}

func TestOpenAIGatewayServiceForwardImages_OAuthStreamingUsesDecodedOutputDimensions(t *testing.T) {
	run := runOpenAIOAuthImageActualSizeTest(t, true)

	events := parseOpenAIImageTestSSEEvents(run.recorder.Body.String())
	completed, ok := findOpenAIImageTestSSEEvent(events, "image_generation.completed")
	require.True(t, ok)
	require.Equal(t, "1672x941", gjson.Get(completed.Data, "size").String())
	require.Equal(t, "auto", gjson.Get(completed.Data, "quality").String())
	require.Equal(t, []string{"1672x941"}, run.result.ImageOutputSizes)
}

func TestOpenAIGatewayServiceForwardImages_APIKeyUsesDecodedOutputDimensionsAndRootSize(t *testing.T) {
	t.Run("non-streaming b64_json overrides smaller input size when size field is omitted", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		reqBody := []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"draw","size":"1024x1024","response_format":"b64_json"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req

		encoded2K := encodeOpenAIImageTestPNG(t, 2048, 2048)
		upstreamBody := fmt.Sprintf(`{"created":1710000010,"data":[{"b64_json":%q}]}`, encoded2K)
		svc := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(upstreamBody)),
			}},
		}
		parsed, err := svc.ParseOpenAIImagesRequest(c, reqBody)
		require.NoError(t, err)

		account := &Account{
			ID:       35,
			Name:     "image-apikey",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "test-api-key",
				"base_url": "https://image-upstream.example/v1",
			},
		}
		result, err := svc.ForwardImages(context.Background(), c, account, reqBody, parsed, "")
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 1, result.ImageCount)
		require.Equal(t, []string{"2048x2048"}, result.ImageOutputSizes)

		ApplyOpenAIImageBillingResolution(result)
		require.Equal(t, ImageBillingSize2K, result.ImageSize)
		require.Equal(t, "1024x1024", result.ImageInputSize)
		require.Equal(t, "2048x2048", result.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, result.ImageSizeSource)
		require.Equal(t, map[string]int{ImageBillingSize2K: 1}, result.ImageSizeBreakdown)
	})

	t.Run("non-streaming URL response reads root size field", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		reqBody := []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"draw","size":"1024x1024","response_format":"url"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req

		upstreamBody := `{"created":1710000011,"size":"1536x1024","data":[{"url":"https://cdn.example.com/out.png"}]}`
		svc := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(upstreamBody)),
			}},
		}
		parsed, err := svc.ParseOpenAIImagesRequest(c, reqBody)
		require.NoError(t, err)

		account := &Account{
			ID:       36,
			Name:     "image-apikey-url",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "test-api-key",
				"base_url": "https://image-upstream.example/v1",
			},
		}
		result, err := svc.ForwardImages(context.Background(), c, account, reqBody, parsed, "")
		require.NoError(t, err)
		require.Equal(t, []string{"1536x1024"}, result.ImageOutputSizes)

		ApplyOpenAIImageBillingResolution(result)
		require.Equal(t, ImageBillingSize2K, result.ImageSize)
		require.Equal(t, "1536x1024", result.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, result.ImageSizeSource)
	})

	t.Run("2k model alias with 1024x1024 upstream PNG still bills at 2K floor", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		reqBody := []byte(`{"model":"gpt-image-2.6-2k","prompt":"draw","size":"1024x1024"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req

		encoded1K := encodeOpenAIImageTestPNG(t, 1024, 1024)
		upstreamBody := fmt.Sprintf(`{"created":1710000012,"size":"1024x1024","data":[{"b64_json":%q}]}`, encoded1K)
		svc := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(upstreamBody)),
			}},
		}
		parsed, err := svc.ParseOpenAIImagesRequest(c, reqBody)
		require.NoError(t, err)

		account := &Account{
			ID:       124,
			Name:     "Image2-0.1-2k/4k",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":       "test-api-key",
				"base_url":      "https://image-upstream.example/v1",
				"model_mapping": map[string]any{"gpt-image-2.6-2k": "gpt-image-2.6-sunburst-t"},
			},
		}
		result, err := svc.ForwardImages(context.Background(), c, account, reqBody, parsed, "")
		require.NoError(t, err)
		require.Equal(t, "gpt-image-2.6-2k", result.Model)
		require.Equal(t, "gpt-image-2.6-sunburst-t", result.UpstreamModel)
		require.Equal(t, []string{"1024x1024"}, result.ImageOutputSizes)

		ApplyOpenAIImageBillingResolution(result)
		require.Equal(t, ImageBillingSize2K, result.ImageSize)
		require.Equal(t, "1024x1024", result.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, result.ImageSizeSource)
	})

	t.Run("streaming API key image_edit.completed decodes b64_json dimensions", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		reqBody := []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"edit","size":"1024x1024","stream":true,"image":"https://cdn.example.com/in.png"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = req

		encodedEdit := encodeOpenAIImageTestPNG(t, 2048, 1152)
		sseBody := fmt.Sprintf(
			"event: image_edit.partial_image\ndata: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AA==\",\"partial_image_index\":0}\n\n"+
				"event: image_edit.completed\ndata: {\"type\":\"image_edit.completed\",\"b64_json\":%q}\n\n",
			encodedEdit,
		)
		svc := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sseBody)),
			}},
		}
		parsed, err := svc.ParseOpenAIImagesRequest(c, reqBody)
		require.NoError(t, err)

		account := &Account{
			ID:       79,
			Name:     "image-apikey-stream-edit",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "test-api-key",
				"base_url": "https://image-upstream.example/v1",
			},
		}
		result, err := svc.ForwardImages(context.Background(), c, account, reqBody, parsed, "")
		require.NoError(t, err)
		require.Equal(t, 1, result.ImageCount)
		require.Equal(t, []string{"2048x1152"}, result.ImageOutputSizes)

		ApplyOpenAIImageBillingResolution(result)
		require.Equal(t, ImageBillingSize2K, result.ImageSize)
		require.Equal(t, "2048x1152", result.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, result.ImageSizeSource)
	})
}

type openAIOAuthImageActualSizeTestRun struct {
	result   *OpenAIForwardResult
	recorder *httptest.ResponseRecorder
	upstream *httpUpstreamRecorder
}

func runOpenAIOAuthImageActualSizeTest(t *testing.T, stream bool) openAIOAuthImageActualSizeTestRun {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body := []byte(fmt.Sprintf(`{"model":"gpt-image-2","prompt":"draw a test chart","size":"3840x2160","quality":"low","output_format":"png","stream":%t}`, stream))
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set("api_key", &APIKey{ID: 42})

	encoded := encodeOpenAIImageTestPNG(t, 1672, 941)
	upstreamBody := fmt.Sprintf(
		"data: {\"type\":\"response.created\",\"response\":{\"created_at\":1710000000,\"tools\":[{\"type\":\"image_generation\",\"model\":\"gpt-image-2\",\"size\":\"auto\",\"quality\":\"auto\",\"output_format\":\"png\"}]}}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"created_at\":1710000000,\"tools\":[{\"type\":\"image_generation\",\"model\":\"gpt-image-2\",\"size\":\"auto\",\"quality\":\"auto\",\"output_format\":\"png\"}],\"output\":[{\"id\":\"ig_actual_size\",\"type\":\"image_generation_call\",\"result\":%q}]}}\n\n"+
			"data: [DONE]\n\n",
		encoded,
	)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": []string{"text/event-stream"},
			"X-Request-Id": []string{"req_img_actual_size"},
		},
		Body: io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)

	account := &Account{
		ID:       1,
		Name:     "openai-oauth",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "token-123",
			"chatgpt_account_id": "acct-123",
		},
	}
	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	return openAIOAuthImageActualSizeTestRun{result: result, recorder: rec, upstream: upstream}
}

func encodeOpenAIImageTestPNG(t *testing.T, width, height int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	img.SetNRGBA(0, 0, color.NRGBA{R: 0xff, A: 0xff})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func encodeOpenAIImageTestJPEG(t *testing.T, width, height int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	img.SetNRGBA(0, 0, color.NRGBA{G: 0xff, A: 0xff})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func encodeOpenAIImageTestWebPVP8X(width, height int) string {
	header := make([]byte, 30)
	copy(header[0:4], "RIFF")
	copy(header[8:12], "WEBP")
	copy(header[12:16], "VP8X")
	width--
	height--
	header[24], header[25], header[26] = byte(width), byte(width>>8), byte(width>>16)
	header[27], header[28], header[29] = byte(height), byte(height>>8), byte(height>>16)
	return base64.StdEncoding.EncodeToString(header)
}

func encodeOpenAIImageTestWebPVP8(width, height int) string {
	header := make([]byte, 30)
	copy(header[0:4], "RIFF")
	copy(header[8:12], "WEBP")
	copy(header[12:16], "VP8 ")
	copy(header[23:26], "\x9d\x01\x2a")
	binary.LittleEndian.PutUint16(header[26:28], uint16(width))
	binary.LittleEndian.PutUint16(header[28:30], uint16(height))
	return base64.StdEncoding.EncodeToString(header)
}

func encodeOpenAIImageTestWebPVP8L(width, height int) string {
	header := make([]byte, 25)
	copy(header[0:4], "RIFF")
	copy(header[8:12], "WEBP")
	copy(header[12:16], "VP8L")
	header[20] = 0x2f
	width--
	height--
	header[21] = byte(width)
	header[22] = byte(width>>8)&0x3f | byte(height&0x03)<<6
	header[23] = byte(height >> 2)
	header[24] = byte(height>>10) & 0x0f
	return base64.StdEncoding.EncodeToString(header)
}
