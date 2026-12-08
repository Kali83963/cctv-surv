//go:build !ffmpeg

package decode

// New is unavailable without the ffmpeg build tag.
func New(codec string, outW, outH int) (Decoder, error) { return nil, ErrUnavailable }
