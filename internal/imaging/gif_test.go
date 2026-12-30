// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"os"
	"reflect"
	"testing"

	"github.com/olegiv/ocms-go/internal/model"
)

func gifFixture(t *testing.T, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White}
	g := &gif.GIF{
		Config:    image.Config{Width: 12, Height: 10, ColorModel: palette},
		LoopCount: 3, BackgroundIndex: 1,
	}
	for i := range frames {
		frame := image.NewPaletted(image.Rect(1, 2, 8, 9), palette)
		if i%2 != 0 {
			frame = image.NewPaletted(image.Rect(5, 4, 11, 8), color.Palette{color.Transparent, color.RGBA{R: 180, A: 255}})
		}
		frame.Pix[1] = 1
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 5+i)
		g.Disposal = append(g.Disposal, byte(1+i%3))
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProcessAnimatedGIF(t *testing.T) {
	data := gifFixture(t, 3)
	// Comments and content beyond the trailer must not survive re-encoding.
	data = append(data[:len(data)-1], []byte("\x21\xfe\x07private\x00\x3btrailing")...)
	want, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	result, err := NewProcessor(t.TempDir()).ProcessImage(bytes.NewReader(data), "test", "card.gif")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(result.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gif.DecodeAll(bytes.NewReader(stored))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("animation changed, got %d frames, loop %d, delays %v, disposal %v", len(got.Image), got.LoopCount, got.Delay, got.Disposal)
	}
	if bytes.Contains(stored, []byte("private")) || bytes.Contains(stored, []byte("trailing")) {
		t.Fatal("stored non-image data")
	}
	if result.Width != 12 || result.Height != 10 || result.Downscaled || result.Size != int64(len(stored)) || result.MimeType != model.MimeTypeGIF {
		t.Fatalf("original metadata = %+v", result)
	}
	w, h, mime, err := ValidateImage(bytes.NewReader(stored))
	if err != nil || w != 12 || h != 10 || mime != model.MimeTypeGIF {
		t.Fatalf("archive validation returned %dx%d %s, %v", w, h, mime, err)
	}
}

func TestGIFRefusesInvalidFrames(t *testing.T) {
	data := gifFixture(t, 2)
	// Start with a valid first frame, then damage the second frame's LZW code size.
	corrupt := bytes.Clone(data)
	last := bytes.LastIndex(corrupt, []byte{0x2c, 5, 0, 4, 0})
	if last < 0 {
		t.Fatal("missing second image descriptor")
	}
	corrupt[last+10+6] = 0
	empty := bytes.Clone(data)
	binary.LittleEndian.PutUint16(empty[last+5:], 0)
	for name, input := range map[string][]byte{
		"corrupt later frame": corrupt, "empty frame": empty,
		"missing trailer": data[:len(data)-1], "truncated frame": data[:last+3],
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			_, err := NewProcessor(dir).ProcessImage(bytes.NewReader(input), "test", "broken.gif")
			if !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("ProcessImage error = %v", err)
			}
			if _, _, _, err := ValidateImage(bytes.NewReader(input)); !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("ValidateImage error = %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("refused GIF left files: %v, %v", entries, err)
			}
		})
	}
}

func TestGIFBudget(t *testing.T) {
	// Exercise the preflight alone so the boundary cases require no large
	// pixel buffers. Frame data is opaque to the block walker.
	header := []byte("GIF89a\x10\x27\x88\x13\x00\x00\x00")
	frame := []byte{0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2, 3, 0x2c, 0x3b, 0x21, 0}
	check := func(n int, ok bool) {
		t.Helper()
		data := append(bytes.Clone(header), bytes.Repeat(frame, n)...)
		err := checkGIFBudget(append(data, 0x3b))
		if (err == nil) != ok {
			t.Fatalf("%d frames, allowed=%t: %v", n, ok, err)
		}
	}
	check(maxGIFFrames, true)
	check(maxGIFFrames+1, false)
	binary.LittleEndian.PutUint16(frame[5:7], 10000)
	binary.LittleEndian.PutUint16(frame[7:9], 4000)
	check(maxGIFPixels/40_000_000, true)
	check(maxGIFPixels/40_000_000+1, false)
}

func TestGIFSingleFrameAndOversizedMigration(t *testing.T) {
	p := NewProcessor(t.TempDir())
	result, err := p.ProcessImage(bytes.NewReader(gifFixture(t, 1)), "test", "still.gif")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(result.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(stored))
	if err != nil || len(g.Image) != 1 {
		t.Fatalf("expected a single-frame GIF, got %v, %v", g, err)
	}
	oversized := gifFixture(t, 2)
	binary.LittleEndian.PutUint16(oversized[6:8], MaxImageWidth+1)
	_, err = p.ProcessImageWithOptions(bytes.NewReader(oversized), "test", "oversized.gif", ProcessOptions{DownscaleOversized: true})
	if !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("oversized animation must not silently become a still: %v", err)
	}
}
