package probe

import (
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"time"

	"github.com/klippa-app/go-pdfium/requests"
	"shareportlite/internal/pdfpage"
)

type PDFResult struct {
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	DurationMS int64  `json:"durationMs"`
	Backend    string `json:"backend"`
}

func RenderPDF(ctx context.Context, input, output string) (PDFResult, error) {
	start := time.Now()
	source, err := os.Open(input)
	if err != nil {
		return PDFResult{}, err
	}
	defer source.Close()

	const maxInput = 32 << 20
	data, err := io.ReadAll(io.LimitReader(source, maxInput+1))
	if err != nil {
		return PDFResult{}, err
	}
	if len(data) > maxInput {
		return PDFResult{}, errors.New("PDF exceeds the 32 MiB probe limit")
	}

	pool, err := pdfpage.NewPool(ctx, nil)
	if err != nil {
		return PDFResult{}, fmt.Errorf("initialize embedded PDFium: %w", err)
	}
	defer pool.Close()

	instance, err := pool.GetInstance(10 * time.Second)
	if err != nil {
		return PDFResult{}, fmt.Errorf("get a PDFium instance: %w", err)
	}
	defer instance.Close()

	doc, err := instance.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return PDFResult{}, fmt.Errorf("invalid or unreadable PDF: %w", err)
	}
	defer instance.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})

	rendered, err := instance.RenderPageInDPI(&requests.RenderPageInDPI{
		DPI: 120,
		Page: requests.Page{ByIndex: &requests.PageByIndex{
			Document: doc.Document, Index: 0,
		}},
	})
	if err != nil {
		return PDFResult{}, fmt.Errorf("render PDF page 1: %w", err)
	}
	defer rendered.Cleanup()
	image := rendered.Result.Image
	if image == nil {
		return PDFResult{}, errors.New("PDF rendering returned no image")
	}
	size := image.Bounds().Size()

	destination, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return PDFResult{}, fmt.Errorf("create PNG: %w", err)
	}
	if err := errors.Join(png.Encode(destination, image), destination.Close()); err != nil {
		_ = os.Remove(output)
		return PDFResult{}, fmt.Errorf("write PNG: %w", err)
	}
	return PDFResult{
		Width: size.X, Height: size.Y,
		DurationMS: time.Since(start).Milliseconds(), Backend: "embedded PDFium WebAssembly",
	}, nil
}
