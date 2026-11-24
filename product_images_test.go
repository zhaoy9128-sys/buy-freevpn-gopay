package main

import (
	"bytes"
	"image"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"testing"
)

func TestProductImageUpload(t *testing.T) {
	var pngData bytes.Buffer
	png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("slug", "sample-product")
	file, _ := mw.CreateFormFile("featured_image", "logo.png")
	file.Write(pngData.Bytes())
	mw.Close()
	req := httptest.NewRequest("POST", "/admin/product", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	data, mime, ok := productForm(httptest.NewRecorder(), req)
	if !ok || len(data) == 0 || mime != "image/png" || req.PostForm.Get("slug") != "sample-product" {
		t.Fatal("upload did not preserve product fields and image")
	}
	if len(imageKey(data)) != 64 {
		t.Fatal("invalid image key")
	}
	if _, _, err := normalizeProductImage([]byte(`<svg onload="alert(1)"></svg>`)); err == nil {
		t.Fatal("accepted active SVG")
	}
	if _, _, err := normalizeProductImage(pngData.Bytes()[:20]); err == nil {
		t.Fatal("accepted truncated image")
	}
}
