// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package imaging

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/gif"
	"io"
)

// DecodeAll retains a byte per frame pixel, plus palettes and frame metadata.
// A limit on the logical screen alone cannot bound those allocations.
const (
	maxGIFFrames = 2048
	maxGIFPixels = 160_000_000
)

// decodeGIF is called after the usual byte and logical screen checks.
func decodeGIF(data []byte) (*gif.GIF, error) {
	if err := checkGIFBudget(data); err != nil {
		return nil, fmt.Errorf("%w: GIF: %w", ErrInvalidImage, err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode GIF: %w", ErrInvalidImage, err)
	}
	return g, nil
}

// Walk block boundaries before decoding. Counting image separator bytes would
// also count arbitrary bytes in palettes, extension blocks and compressed data.
func checkGIFBudget(data []byte) error {
	buf := bytes.NewBuffer(data)
	header := buf.Next(13) // Signature, version and logical screen descriptor.
	if len(header) != 13 {
		return io.ErrUnexpectedEOF
	}
	buf.Next(gifColorTableSize(header[10]))
	var frames int
	var pixels int64
	for {
		block, err := buf.ReadByte()
		if err != nil {
			return io.ErrUnexpectedEOF
		}
		switch block {
		case 0x3b: // Trailer.
			return nil
		case 0x21: // Extension.
			label, err := buf.ReadByte()
			if err != nil || buf.Len() == 0 {
				return io.ErrUnexpectedEOF
			}
			// Plain text and application extensions have an initial header
			// before their data sub-blocks. Keep the walk aligned with image/gif.
			if (label == 0x01 && buf.Bytes()[0] != 12) || (label == 0xff && buf.Bytes()[0] == 0) {
				return fmt.Errorf("invalid extension header")
			}
		case 0x2c: // Image descriptor. Optimized frames may be smaller than the screen.
			frame := buf.Next(9)
			if len(frame) != 9 {
				return io.ErrUnexpectedEOF
			}
			w := int64(binary.LittleEndian.Uint16(frame[4:6]))
			h := int64(binary.LittleEndian.Uint16(frame[6:8]))
			if w == 0 || h == 0 {
				return fmt.Errorf("empty frame")
			}
			frames++
			pixels += w * h
			if frames > maxGIFFrames || pixels > maxGIFPixels {
				return fmt.Errorf("animation exceeds frame or pixel limit")
			}
			buf.Next(gifColorTableSize(frame[8]) + 1) // Local table and LZW code size.
		default:
			return fmt.Errorf("invalid block type %#x", block)
		}
		// Both extensions and image data end with a zero-length sub-block.
		for {
			n, err := buf.ReadByte()
			if err != nil {
				return io.ErrUnexpectedEOF
			}
			if n == 0 {
				break
			}
			buf.Next(int(n))
		}
	}
}

func gifColorTableSize(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 * (2 << (flags & 7))
}
