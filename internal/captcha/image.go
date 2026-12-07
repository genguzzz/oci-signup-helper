package captcha

import (
	"bytes"
	"image"
	_ "image/jpeg" // decode JPEG tiles
	_ "image/png"
	"math"

	"golang.org/x/image/draw"
)

// IsPlaceholderTile is true for a tile that is still hCaptcha's grey loading placeholder.
//
// Measured on the live widget: placeholders are flat grey (luma stddev ~7, saturation 0); real
// pictures have stddev above 25 and saturation above 30. The image is scaled to 48x48 (bicubic,
// as PIL's resize default) before measuring. Undecodable data is not a placeholder (Python
// returns False when PIL cannot open it); empty data is.
func IsPlaceholderTile(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return false
	}
	small := image.NewRGBA(image.Rect(0, 0, 48, 48))
	draw.CatmullRom.Scale(small, small.Bounds(), src, src.Bounds(), draw.Src, nil)
	lumaSD, satMean := tileStats(small)
	return lumaSD < PlaceholderMaxStddev && satMean < PlaceholderMaxSaturation
}

// tileStats returns the population stddev of PIL "L" luma and the mean of PIL HSV saturation.
func tileStats(img *image.RGBA) (float64, float64) {
	var sum, sum2, satSum float64
	n := 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			o := img.PixOffset(x, y)
			r, g, bl := int(img.Pix[o]), int(img.Pix[o+1]), int(img.Pix[o+2])
			// PIL ITU-R 601-2 luma with rounding.
			l := float64((r*19595 + g*38470 + bl*7471 + 0x8000) >> 16)
			sum += l
			sum2 += l * l
			mx := max(r, g, bl)
			mn := min(r, g, bl)
			s := 0.0
			if mx > 0 {
				s = math.Floor(float64(mx-mn) * 255.0 / float64(mx))
			}
			satSum += s
			n++
		}
	}
	mean := sum / float64(n)
	variance := sum2/float64(n) - mean*mean
	if variance < 0 {
		variance = 0
	}
	return math.Sqrt(variance), satSum / float64(n)
}
