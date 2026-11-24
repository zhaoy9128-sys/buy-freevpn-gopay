package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
)

// Decode and re-encode uploads so public assets contain only raster image data.
func normalizeProductImage(data []byte) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") || cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > 16000000 {
		return nil, "", fmt.Errorf("请选择 PNG 或 JPEG 图片，像素总数不超过 1600 万")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	var out bytes.Buffer
	if format == "jpeg" {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 90})
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil {
		return nil, "", err
	}
	if out.Len() > 4<<20 {
		return nil, "", fmt.Errorf("图片处理后过大，请缩小图片")
	}
	return out.Bytes(), "image/" + format, nil
}

func productForm(w http.ResponseWriter, r *http.Request) (data []byte, mime string, ok bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return nil, "", boundedForm(w, r)
	}
	r.Body = http.MaxBytesReader(w, r.Body, (2<<20)+(64<<10))
	if err := r.ParseMultipartForm(3 << 20); err != nil {
		http.Error(w, "上传失败：图片最大 2 MB。", 400)
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, _, err := r.FormFile("featured_image")
	if err == http.ErrMissingFile {
		return nil, "", true
	}
	if err != nil {
		http.Error(w, "无法读取图片。", 400)
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		http.Error(w, "图片最大 2 MB。", 400)
		return
	}
	data, mime, err = normalizeProductImage(raw)
	if err != nil {
		http.Error(w, "图片无效，请上传 PNG 或 JPEG（最大 2 MB，1600 万像素）。", 400)
		return
	}
	return data, mime, true
}

func imageKey(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func (a *app) productImage(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != 32 {
		http.NotFound(w, r)
		return
	}
	var data []byte
	var mime string
	if err = a.db.QueryRowContext(r.Context(), "SELECT content,mime FROM product_images WHERE key=$1", key).Scan(&data, &mime); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+key+`"`)
	if r.Header.Get("If-None-Match") == `"`+key+`"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Write(data)
}
