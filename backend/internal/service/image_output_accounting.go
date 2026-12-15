package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/tidwall/gjson"
)

type openAIImageOutputCounter struct {
	seen         map[string]struct{}
	seenSizes    map[string]string
	seenOrder    []string
	dataSizes    []string
	count        int
	maxDataCount int
}

func newOpenAIImageOutputCounter() *openAIImageOutputCounter {
	return &openAIImageOutputCounter{
		seen:      make(map[string]struct{}),
		seenSizes: make(map[string]string),
	}
}

func (c *openAIImageOutputCounter) Count() int {
	if c == nil {
		return 0
	}
	if c.maxDataCount > c.count {
		return c.maxDataCount
	}
	return c.count
}

func (c *openAIImageOutputCounter) Sizes() []string {
	if c == nil {
		return nil
	}
	sizes := make([]string, 0, len(c.seenOrder)+len(c.dataSizes))
	for _, key := range c.seenOrder {
		if size := strings.TrimSpace(c.seenSizes[key]); size != "" {
			sizes = append(sizes, size)
		}
	}
	if len(sizes) == 0 && len(c.dataSizes) > 0 {
		sizes = append(sizes, c.dataSizes...)
	}
	if len(sizes) == 0 {
		return nil
	}
	return sizes
}

func (c *openAIImageOutputCounter) AddJSONResponse(body []byte) {
	if c == nil || len(body) == 0 || !gjson.ValidBytes(body) {
		return
	}
	root := gjson.ParseBytes(body)
	rootSize := strings.TrimSpace(root.Get("size").String())
	c.addDataArray(root.Get("data"), rootSize)
	c.addOutputArray(root.Get("output"))
	c.addOutputArray(root.Get("response.output"))
}

func (c *openAIImageOutputCounter) AddSSEData(data []byte) {
	if c == nil || len(data) == 0 || strings.TrimSpace(string(data)) == "[DONE]" || !gjson.ValidBytes(data) {
		return
	}
	root := gjson.ParseBytes(data)
	rootSize := strings.TrimSpace(root.Get("size").String())
	c.addDataArray(root.Get("data"), rootSize)
	eventType := strings.TrimSpace(root.Get("type").String())
	switch eventType {
	case "response.output_item.done":
		c.addImageOutputItem(root.Get("item"), rootSize)
	case "response.completed", "response.done":
		c.addOutputArray(root.Get("response.output"))
	case "image_generation.completed", "image_edit.completed":
		if item := root.Get("item"); item.Exists() {
			c.addImageOutputItem(item, rootSize)
			return
		}
		if output := root.Get("output"); output.Exists() {
			c.addImageOutputItem(output, rootSize)
			return
		}
		c.addImageOutputItem(root, "")
	}
}

func (c *openAIImageOutputCounter) AddSSEBody(body string) {
	if c == nil || strings.TrimSpace(body) == "" {
		return
	}
	forEachOpenAISSEDataPayload(body, c.AddSSEData)
}

func (c *openAIImageOutputCounter) addDataArray(data gjson.Result, fallbackSize string) {
	if !data.IsArray() {
		return
	}
	items := data.Array()
	imageCount := 0
	sizes := make([]string, 0, len(items))
	for _, item := range items {
		if !item.IsObject() {
			continue
		}
		b64 := strings.TrimSpace(item.Get("b64_json").String())
		rawURL := strings.TrimSpace(item.Get("url").String())
		if b64 == "" && rawURL == "" {
			continue
		}
		imageCount++
		encodedPayload := b64
		if encodedPayload == "" {
			encodedPayload = rawURL
		}
		if size := resolveOpenAIImageOutputSize(encodedPayload, item.Get("size").String(), fallbackSize); size != "" {
			sizes = append(sizes, size)
		}
	}
	if imageCount > c.maxDataCount {
		c.maxDataCount = imageCount
	}
	if len(sizes) > 0 && len(sizes) >= len(c.dataSizes) {
		c.dataSizes = sizes
	}
}

func (c *openAIImageOutputCounter) addOutputArray(output gjson.Result) {
	if !output.IsArray() {
		return
	}
	output.ForEach(func(_, item gjson.Result) bool {
		c.addImageOutputItem(item, "")
		return true
	})
}

func (c *openAIImageOutputCounter) addImageOutputItem(item gjson.Result, fallbackSize string) {
	if !item.Exists() || !item.IsObject() {
		return
	}
	itemType := strings.TrimSpace(item.Get("type").String())
	if itemType != "" && itemType != "image_generation_call" && itemType != "image_generation.completed" && itemType != "image_edit.completed" {
		return
	}
	if isOpenAIImagePartialItem(item, itemType) {
		return
	}
	result := strings.TrimSpace(item.Get("result").String())
	if result == "" {
		result = strings.TrimSpace(item.Get("b64_json").String())
	}
	if result == "" {
		result = strings.TrimSpace(item.Get("url").String())
	}
	if result == "" {
		return
	}
	key := strings.TrimSpace(item.Get("id").String())
	if key == "" {
		key = strings.TrimSpace(item.Get("call_id").String())
	}
	if key == "" {
		key = hashOpenAIImageOutputResult(result)
	}
	if key == "" {
		return
	}
	size := resolveOpenAIImageOutputSize(result, item.Get("size").String(), fallbackSize)
	if _, exists := c.seen[key]; exists {
		if shouldReplaceOpenAIImageOutputSize(c.seenSizes[key], size) {
			c.seenSizes[key] = size
		}
		return
	}
	c.seen[key] = struct{}{}
	c.seenOrder = append(c.seenOrder, key)
	if size != "" {
		c.seenSizes[key] = size
	}
	c.count++
}

func isOpenAIImagePartialItem(item gjson.Result, itemType string) bool {
	if strings.Contains(strings.ToLower(itemType), "partial_image") {
		return true
	}
	return item.Get("partial_image_b64").Exists() ||
		item.Get("partial_image_index").Exists() ||
		item.Get("partial_image").Exists() ||
		item.Get("partial_image_url").Exists()
}

func resolveOpenAIImageOutputSize(encodedPayload string, declaredSize string, fallbackSize string) string {
	// Decoded image header dimensions from actual bytes are authoritative over
	// declared metadata (e.g. "auto", omitted size, or mismatched upstream labels).
	if actual := detectOpenAIImageResultSize(encodedPayload); actual != "" {
		return actual
	}
	declared := strings.TrimSpace(declaredSize)
	fallback := strings.TrimSpace(fallbackSize)
	if declared != "" {
		if _, ok := ClassifyImageBillingTier(declared); ok || fallback == "" {
			return declared
		}
		if _, ok := ClassifyImageBillingTier(fallback); ok {
			return fallback
		}
		return declared
	}
	return fallback
}

func shouldReplaceOpenAIImageOutputSize(existing string, candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return true
	}
	_, existingOK := ClassifyImageBillingTier(existing)
	_, candidateOK := ClassifyImageBillingTier(candidate)
	return !existingOK && candidateOK
}

func hashOpenAIImageOutputResult(result string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(result))
	return hex.EncodeToString(sum[:])
}

func countOpenAIResponseImageOutputsFromJSONBytes(body []byte) int {
	counter := newOpenAIImageOutputCounter()
	counter.AddJSONResponse(body)
	return counter.Count()
}

func collectOpenAIResponseImageOutputSizesFromJSONBytes(body []byte) []string {
	counter := newOpenAIImageOutputCounter()
	counter.AddJSONResponse(body)
	return counter.Sizes()
}

func countOpenAIImageOutputsFromSSEBody(body string) int {
	counter := newOpenAIImageOutputCounter()
	counter.AddSSEBody(body)
	return counter.Count()
}

func collectOpenAIImageOutputSizesFromSSEBody(body string) []string {
	counter := newOpenAIImageOutputCounter()
	counter.AddSSEBody(body)
	return counter.Sizes()
}
