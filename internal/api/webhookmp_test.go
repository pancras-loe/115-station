package api

import "testing"

func TestMultipartJSONPart(t *testing.T) {
	body := "--6ba6f57b\r\nContent-Type: application/json; charset=utf-8\r\nContent-Disposition: form-data; name=data\r\n\r\n{\"Event\":\"library.new\",\"Item\":{\"Name\":\"X\"}}\r\n--6ba6f57b--\r\n"
	inner, ok := multipartJSONPart([]byte(body))
	if !ok {
		t.Fatal("应剥出 JSON part")
	}
	payload, ok := webhookPayload([]byte(body))
	if !ok {
		t.Fatal("webhookPayload 应成功")
	}
	if payload["Event"] != "library.new" {
		t.Fatalf("Event = %v", payload["Event"])
	}
	_ = inner
	// 纯 JSON 也照常走
	payload2, ok := webhookPayload([]byte(`{"Event":"test"}`))
	if !ok || payload2["Event"] != "test" {
		t.Fatal("纯 JSON 应直接解析")
	}
}
