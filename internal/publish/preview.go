package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klippa-app/go-pdfium/requests"
	"github.com/tetratelabs/wazero"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"shareportlite/internal/pdfpage"
)

const (
	maxPreviewInput  = 32 << 20
	maxPreviewPixels = 16 << 20
	maxPreviewEdge   = 1600
	maxCacheBytes    = 128 << 20
)

var errPreview = errors.New("invalid or oversized preview")

type renderer struct {
	dir          string
	slot         chan struct{}
	compileCache wazero.CompilationCache
}

type rendition struct {
	pages       int
	contentType string
	data        []byte
}

func (r *renderer) close() {
	r.slot <- struct{}{}
	defer func() { <-r.slot }()
	if r.compileCache != nil {
		_ = r.compileCache.Close(context.Background())
	}
}

func previewFormat(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpeg", ".jpg":
		return "jpeg"
	case ".png":
		return "png"
	case ".gif":
		return "gif"
	case ".webp":
		return "webp"
	case ".pdf":
		return "pdf"
	default:
		return ""
	}
}

func (r *renderer) render(ctx context.Context, file *os.File, info os.FileInfo, sourceStamp fileStamp, format string, page int) (rendition, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-ctx.Done():
		return rendition{}, ctx.Err()
	}
	if info.Size() > maxPreviewInput {
		return rendition{}, errPreview
	}
	key := sha256.Sum256(fmt.Appendf(nil, "v1:%s:%d:%d:%d:%s:%d", sourceStamp.key, sourceStamp.change, info.Size(), info.ModTime().UnixNano(), format, page))
	cachePath := filepath.Join(r.dir, fmt.Sprintf("%x.preview", key))
	contentType := "image/png"
	if format == "gif" {
		contentType = "image/gif"
	}
	if cached, err := os.ReadFile(cachePath); err == nil && len(cached) >= 4 {
		now := time.Now()
		_ = os.Chtimes(cachePath, now, now)
		return rendition{int(binary.LittleEndian.Uint32(cached[:4])), contentType, cached[4:]}, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPreviewInput+1))
	if err != nil || len(data) > maxPreviewInput {
		return rendition{}, errPreview
	}
	var output bytes.Buffer
	pages := 1
	if format == "pdf" {
		if r.compileCache == nil {
			r.compileCache = wazero.NewCompilationCache()
		}
		pages, err = r.pdf(ctx, data, page, &output)
	} else {
		err = renderImage(data, format, page, &output)
	}
	if err != nil {
		return rendition{}, err
	}
	if ctx.Err() != nil {
		return rendition{}, ctx.Err()
	}
	if current, err := file.Stat(); err == nil && current.Size() == info.Size() && current.ModTime() == info.ModTime() {
		if currentStamp, err := stamp(file); err == nil && currentStamp == sourceStamp {
			r.cache(cachePath, pages, output.Bytes())
		}
	}
	return rendition{pages, contentType, output.Bytes()}, nil
}

func (r *renderer) pdf(ctx context.Context, data []byte, page int, output io.Writer) (int, error) {
	pool, err := pdfpage.NewPool(ctx, r.compileCache)
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	instance, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		return 0, err
	}
	defer instance.Close()
	doc, err := instance.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return 0, err
	}
	defer instance.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	count, err := instance.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil || count.PageCount < 1 {
		return 0, errPreview
	}
	if page < 0 {
		return count.PageCount, nil
	}
	if page >= count.PageCount {
		return 0, errMissing
	}
	rendered, err := instance.RenderPageInPixels(&requests.RenderPageInPixels{
		Page: requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: page}}, Width: maxPreviewEdge, Height: maxPreviewEdge,
	})
	if err != nil {
		return 0, err
	}
	defer rendered.Cleanup()
	if rendered.Result.Image == nil {
		return 0, errPreview
	}
	return count.PageCount, png.Encode(output, rendered.Result.Image)
}

func renderImage(data []byte, format string, page int, output io.Writer) error {
	config, detected, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || detected != format || config.Width <= 0 || config.Height <= 0 ||
		int64(config.Width)*int64(config.Height) > maxPreviewPixels {
		return errPreview
	}
	if format == "gif" {
		if !boundedGIF(data) {
			return errPreview
		}
		animation, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil || len(animation.Image) == 0 {
			return errPreview
		}
		if page < 0 {
			return nil
		}
		return gif.EncodeAll(output, animation)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if page < 0 {
		return nil
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if largest := max(w, h); largest > maxPreviewEdge {
		dest := image.NewNRGBA(image.Rect(0, 0, max(1, w*maxPreviewEdge/largest), max(1, h*maxPreviewEdge/largest)))
		draw.ApproxBiLinear.Scale(dest, dest.Bounds(), img, img.Bounds(), draw.Src, nil)
		img = dest
	}
	return png.Encode(output, img)
}

// Bound the aggregate decoded frame pixels before gif.DecodeAll allocates them.
func boundedGIF(data []byte) bool {
	if len(data) < 13 {
		return false
	}
	cursor, frames, pixels := 13, 0, 0
	if data[10]&0x80 != 0 {
		cursor += 3 << (1 + (data[10] & 7))
	}
	skipBlocks := func() bool {
		for cursor < len(data) {
			length := int(data[cursor])
			cursor++
			if length == 0 {
				return true
			}
			cursor += length
		}
		return false
	}
	for cursor < len(data) {
		tag := data[cursor]
		cursor++
		switch tag {
		case 0x3b:
			return frames > 0
		case 0x21:
			cursor++
			if !skipBlocks() {
				return false
			}
		case 0x2c:
			if cursor+9 > len(data) {
				return false
			}
			width := int(binary.LittleEndian.Uint16(data[cursor+4:]))
			height := int(binary.LittleEndian.Uint16(data[cursor+6:]))
			flags := data[cursor+8]
			frames++
			pixels += width * height
			if frames > 256 || pixels > 2*maxPreviewPixels || width*height == 0 {
				return false
			}
			cursor += 9
			if flags&0x80 != 0 {
				cursor += 3 << (1 + (flags & 7))
			}
			cursor++
			if !skipBlocks() {
				return false
			}
		default:
			return false
		}
	}
	return false
}

func (r *renderer) cache(path string, pages int, data []byte) {
	if len(data) > maxCacheBytes || os.MkdirAll(r.dir, 0700) != nil {
		return
	}
	tmp, err := os.CreateTemp(r.dir, "render-*.tmp")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], uint32(pages))
	_, err1 := tmp.Write(header[:])
	_, err2 := tmp.Write(data)
	if errors.Join(err1, err2, tmp.Close()) != nil || os.Rename(tmp.Name(), path) != nil {
		return
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return
	}
	var total int64
	list := []os.FileInfo{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".preview") {
			continue
		}
		if info, err := entry.Info(); err == nil {
			list = append(list, info)
			total += info.Size()
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ModTime().Before(list[j].ModTime()) })
	for i, info := range list {
		if total <= maxCacheBytes && len(list)-i <= 512 {
			break
		}
		if os.Remove(filepath.Join(r.dir, info.Name())) == nil {
			total -= info.Size()
		}
	}
}
