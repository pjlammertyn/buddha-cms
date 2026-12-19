//go:build !cgo

package media

import (
	"image"
	"io"

	"github.com/HugoSmits86/nativewebp"
)

func encodeWebP(w io.Writer, img image.Image) error {
	return nativewebp.Encode(w, img, nil)
}
