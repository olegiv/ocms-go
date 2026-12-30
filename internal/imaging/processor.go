// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package imaging

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/disintegration/imaging"
	"github.com/rwcarlsen/goexif/exif"
	_ "golang.org/x/image/webp" // WebP decoder

	"github.com/olegiv/ocms-go/internal/model"
)

// ErrInvalidImage identifies corrupt, unsupported or over-limit image content.
// Read, storage and encoding faults retain their original server-error identity.
var ErrInvalidImage = errors.New("invalid image")

// MaxImageWidth and MaxImageHeight are the stored-image dimension caps. They
// are exported so callers that downscale can report the limit they fitted to.
const (
	MaxImageWidth  = 10000
	MaxImageHeight = 10000
)

const (
	maxImageWidth  = MaxImageWidth
	maxImageHeight = MaxImageHeight
	maxImagePixels = 50000000 // 50 megapixels

	// maxDecodablePixels and maxDecodableDimension bound a decode even when the
	// caller opts into downscaling.
	//
	// Peak allocation is the decoded source plus the NRGBA working image, so
	// roughly 5-8 bytes per pixel: 120 MP is a ~0.7-1.0 GB transient. That
	// clears the largest real files a CMS migration carries (a 102 MP
	// medium-format frame; the worst seen here was 84 MP) while keeping a
	// decode bomb from exhausting memory. The per-side limit stops an absurd
	// aspect ratio (100000x1000) from slipping under the pixel count.
	maxDecodablePixels    = 120000000 // 120 megapixels
	maxDecodableDimension = 30000

	// maxDecodableBytes caps how many bytes are read into memory before the
	// dimension checks above can even run.
	//
	// The HTTP upload path is already bounded by a 100 MiB request body limit,
	// but that bound lives in the router, not here — so a caller that does not
	// arrive over HTTP inherits nothing. The migrator opens files straight off
	// disk with os.Open, so without this a single oversized file in a source
	// install is read fully into memory before any validation happens, and the
	// byte slice stays live through decode. Matching the HTTP limit keeps the
	// two paths consistent.
	maxDecodableBytes = 100 << 20 // 100 MiB
)

// ProcessOptions controls how ProcessImageWithOptions treats an image that
// exceeds the dimension caps.
type ProcessOptions struct {
	// DownscaleOversized fits an oversized image inside the caps instead of
	// rejecting it. Intended for trusted local files (content migrations), not
	// for untrusted uploads, which must keep the strict reject.
	DownscaleOversized bool
}

// ProcessResult contains the result of processing an uploaded image.
type ProcessResult struct {
	Width    int
	Height   int
	MimeType string
	Size     int64
	FilePath string

	// Downscaled reports whether the image was fitted to the caps. When true,
	// OriginalWidth and OriginalHeight hold the pre-fit dimensions so callers
	// can tell the user what happened.
	Downscaled     bool
	OriginalWidth  int
	OriginalHeight int
}

// VariantResult contains the result of creating an image variant.
type VariantResult struct {
	Type     string
	Width    int
	Height   int
	Size     int64
	FilePath string
}

// Processor handles image processing operations using pure Go libraries.
type Processor struct {
	uploadDir string
}

// NewProcessor creates a new image processor.
func NewProcessor(uploadDir string) *Processor {
	return &Processor{
		uploadDir: uploadDir,
	}
}

// SaveMediaImage writes one image into a declared media storage directory.
// It is used by internal generators that already hold encoded image bytes but
// still need the same UUID validation and root-relative filesystem boundary as
// uploaded and migrated images.
func (p *Processor) SaveMediaImage(storageDir, mediaUUID, filename string, data []byte) (string, error) {
	if !IsCanonicalMediaUUID(mediaUUID) {
		return "", fmt.Errorf("invalid media UUID %q", mediaUUID)
	}
	allowed := false
	for _, candidate := range model.MediaStorageDirs() {
		if storageDir == candidate {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("invalid media storage directory %q", storageDir)
	}
	return p.saveImageFile(filepath.Join(storageDir, mediaUUID), filename, data)
}

// ProcessImage reads an uploaded image file and returns its metadata.
// It saves the original file and returns processing results.
//
// Oversized images are rejected. This is the entry point for untrusted uploads;
// callers handling trusted local files can opt into downscaling with
// ProcessImageWithOptions.
func (p *Processor) ProcessImage(reader io.Reader, uuid, filename string) (*ProcessResult, error) {
	return p.ProcessImageWithOptions(reader, uuid, filename, ProcessOptions{})
}

// ProcessImageWithOptions reads an image file and returns its metadata, saving
// the processed original.
//
// With opts.DownscaleOversized the image is fitted inside the dimension caps
// rather than rejected, so a content migration does not lose an oversized
// photo. maxDecodablePixels still applies: past that point the file is refused
// whatever the caller asked for, because the decode itself is the risk.
func (p *Processor) ProcessImageWithOptions(reader io.Reader, uuid, filename string, opts ProcessOptions) (*ProcessResult, error) {
	// Read at most maxDecodableBytes, plus one byte so an oversized file is
	// detected rather than silently truncated into a corrupt image.
	data, err := io.ReadAll(io.LimitReader(reader, maxDecodableBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read image data: %w", err)
	}
	if len(data) > maxDecodableBytes {
		return nil, fmt.Errorf("%w: image exceeds maximum size of %d bytes", ErrInvalidImage, int64(maxDecodableBytes))
	}

	// Detect format
	format := detectFormat(data)
	if format == "" {
		return nil, fmt.Errorf("%w: unsupported image format", ErrInvalidImage)
	}

	// Validate dimensions before full decode to prevent decode bomb DoS.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read image config: %w", ErrInvalidImage, err)
	}
	fit, err := validateDecodable(cfg.Width, cfg.Height, opts)
	if err != nil {
		return nil, err
	}

	var img image.Image
	if format == "gif" {
		g, err := decodeGIF(data)
		if err != nil {
			return nil, err
		}
		if len(g.Image) > 1 {
			if fit {
				return nil, fmt.Errorf("%w: cannot downscale an oversized animated GIF", ErrInvalidImage)
			}
			// Re-encode the frames and playback controls without retaining
			// comments, unrelated extensions or bytes after the trailer.
			var buf bytes.Buffer
			if err := gif.EncodeAll(&buf, g); err != nil {
				return nil, fmt.Errorf("failed to encode animated GIF: %w", err)
			}
			return p.saveOriginal(uuid, filename, buf.Bytes(), ProcessResult{
				Width: cfg.Width, Height: cfg.Height, MimeType: model.MimeTypeGIF,
				OriginalWidth: cfg.Width, OriginalHeight: cfg.Height,
			})
		}
		img = g.Image[0]
	} else {
		img, err = imaging.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%w: failed to decode image: %w", ErrInvalidImage, err)
		}
		img = applyOrientation(img, readExifOrientation(bytes.NewReader(data)))
	}

	// Record the pre-fit size, then fit. Fitting after the rotation matters:
	// a 90-degree turn swaps the axes, so fitting first could leave the stored
	// image back over the cap on its long side.
	origBounds := img.Bounds()
	origWidth := origBounds.Dx()
	origHeight := origBounds.Dy()
	if fit {
		fitW, fitH := fitBounds(origWidth, origHeight)
		img = imaging.Fit(img, fitW, fitH, imaging.Lanczos)
	}

	// Get final dimensions
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()

	// Encode without EXIF (pure Go encoders don't preserve EXIF metadata)
	processed, err := encodeImage(img, format, 95)
	if err != nil {
		return nil, fmt.Errorf("failed to encode image: %w", err)
	}

	return p.saveOriginal(uuid, filename, processed, ProcessResult{
		Width:          width,
		Height:         height,
		MimeType:       formatToMimeType(format),
		Downscaled:     width != origWidth || height != origHeight,
		OriginalWidth:  origWidth,
		OriginalHeight: origHeight,
	})
}

func (p *Processor) saveOriginal(uuid, filename string, data []byte, result ProcessResult) (*ProcessResult, error) {
	filePath, err := p.saveImageFile(filepath.Join(model.OriginalsDir, uuid), filename, data)
	if err != nil {
		return nil, fmt.Errorf("failed to save original image: %w", err)
	}
	result.FilePath = filePath
	result.Size = int64(len(data))
	return &result, nil
}

// CreateVariant creates a resized variant of an image.
func (p *Processor) CreateVariant(sourcePath, uuid, filename string, config model.ImageVariantConfig, variantType string) (*VariantResult, error) {
	// Validate dimensions before full decode to prevent decode bomb DoS.
	width, height, err := p.GetImageDimensions(sourcePath)
	if err != nil {
		return nil, err
	}
	if err := validateImageDimensions(width, height); err != nil {
		return nil, err
	}

	// Load source image
	img, err := imaging.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open source image: %w", err)
	}

	// Get source dimensions
	bounds := img.Bounds()
	srcWidth := bounds.Dx()
	srcHeight := bounds.Dy()

	// For non-crop variants, skip only if the source is smaller than the
	// target AND would not be useful as a higher-tier variant. We compare
	// against half the target to avoid skipping legitimate images (e.g.,
	// a 1536x1024 source should still get a large variant even though
	// it's under 1920x1080). imaging.Fit won't upscale.
	if !config.Crop && srcWidth < config.Width/2 && srcHeight < config.Height/2 {
		return nil, nil
	}

	// Process based on mode
	var resized image.Image
	if config.Crop {
		// Crop to exact size from center
		resized = imaging.Fill(img, config.Width, config.Height, imaging.Center, imaging.Lanczos)
	} else {
		// Fit within bounds while maintaining aspect ratio
		resized = imaging.Fit(img, config.Width, config.Height, imaging.Lanczos)
	}

	// Get final dimensions
	resBounds := resized.Bounds()
	newWidth := resBounds.Dx()
	newHeight := resBounds.Dy()

	// Determine output format from filename
	format := detectFormatFromFilename(filename)

	// Encode with quality
	processed, err := encodeImage(resized, format, config.Quality)
	if err != nil {
		return nil, fmt.Errorf("failed to encode variant: %w", err)
	}

	// Save the variant
	variantSubDir := filepath.Join(variantType, uuid)
	variantPath, err := p.saveImageFile(variantSubDir, filename, processed)
	if err != nil {
		return nil, fmt.Errorf("failed to save %s variant: %w", variantType, err)
	}

	return &VariantResult{
		Type:     variantType,
		Width:    newWidth,
		Height:   newHeight,
		Size:     int64(len(processed)),
		FilePath: variantPath,
	}, nil
}

// CreateAllVariants creates all standard variants for an image. It keeps
// going when a variant fails: it returns every variant it created together
// with an error naming each one that failed, so callers can record the
// successes and still report the failures. The error is nil only when every
// variant was created or skipped as larger than the source allows.
func (p *Processor) CreateAllVariants(sourcePath, uuid, filename string) ([]*VariantResult, error) {
	var results []*VariantResult
	var errs []error

	for variantType, config := range model.ImageVariants {
		result, err := p.CreateVariant(sourcePath, uuid, filename, config, variantType)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", variantType, err))
			continue
		}
		if result != nil {
			results = append(results, result)
		}
	}

	switch {
	case len(errs) == 0:
		return results, nil
	case len(results) == 0:
		return nil, fmt.Errorf("all variants failed: %w", errors.Join(errs...))
	default:
		return results, fmt.Errorf("some variants failed: %w", errors.Join(errs...))
	}
}

// GetImageDimensions returns the dimensions of an image file.
func (p *Processor) GetImageDimensions(path string) (width, height int, err error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to open image: %w", err)
	}
	defer func() { _ = file.Close() }()

	// Decode config only for efficiency (doesn't decode full image)
	config, _, err := image.DecodeConfig(file)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read image config: %w", err)
	}

	return config.Width, config.Height, nil
}

// ValidateImage fully decodes an untrusted image after enforcing the same byte,
// dimension, and pixel limits as ProcessImage. It performs no filesystem writes.
func ValidateImage(reader io.Reader) (width, height int, mimeType string, resultErr error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxDecodableBytes+1))
	if err != nil {
		return 0, 0, "", fmt.Errorf("failed to read image data: %w", err)
	}
	if len(data) > maxDecodableBytes {
		return 0, 0, "", fmt.Errorf("%w: image exceeds maximum size of %d bytes", ErrInvalidImage, int64(maxDecodableBytes))
	}
	format := detectFormat(data)
	if format == "" {
		return 0, 0, "", fmt.Errorf("%w: unsupported image format", ErrInvalidImage)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, "", fmt.Errorf("%w: failed to read image config: %w", ErrInvalidImage, err)
	}
	if _, err := validateDecodable(config.Width, config.Height, ProcessOptions{}); err != nil {
		return 0, 0, "", err
	}
	if format == "gif" {
		g, err := decodeGIF(data)
		if err != nil {
			return 0, 0, "", err
		}
		return g.Config.Width, g.Config.Height, model.MimeTypeGIF, nil
	}
	decoded, err := imaging.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, "", fmt.Errorf("%w: failed to decode image: %w", ErrInvalidImage, err)
	}
	bounds := decoded.Bounds()
	width, height = bounds.Dx(), bounds.Dy()
	if err := validateImageDimensions(width, height); err != nil {
		return 0, 0, "", err
	}
	return width, height, formatToMimeType(format), nil
}

// IsImage checks if a MIME type represents an image that can be processed.
func (p *Processor) IsImage(mimeType string) bool {
	switch mimeType {
	case model.MimeTypeJPEG, model.MimeTypePNG, model.MimeTypeGIF, model.MimeTypeWebP:
		return true
	default:
		return false
	}
}

// IsSupportedType checks if a MIME type is supported for upload.
func (p *Processor) IsSupportedType(mimeType string) bool {
	return model.IsSupportedMimeType(mimeType)
}

// DetectMimeType detects the MIME type of image data.
func (p *Processor) DetectMimeType(data []byte) string {
	contentType := http.DetectContentType(data)
	// http.DetectContentType returns types like "image/jpeg; charset=utf-8"
	if idx := strings.Index(contentType, ";"); idx != -1 {
		contentType = contentType[:idx]
	}
	return contentType
}

// DeleteMediaFiles removes all files associated with a media item.
func (p *Processor) DeleteMediaFiles(uuid string) error {
	return DeleteMediaFiles(p.uploadDir, uuid)
}

// readExifOrientation reads the EXIF orientation tag from image data.
// Returns 1 (normal) if orientation cannot be determined.
func readExifOrientation(r io.Reader) int {
	x, err := exif.Decode(r)
	if err != nil {
		return 1
	}

	tag, err := x.Get(exif.Orientation)
	if err != nil {
		return 1
	}

	orientation, err := tag.Int(0)
	if err != nil {
		return 1
	}

	return orientation
}

// applyOrientation applies EXIF orientation transformation to an image.
// Orientation values:
// 1: Normal
// 2: Flip horizontal
// 3: Rotate 180°
// 4: Flip vertical
// 5: Rotate 90° CW + flip horizontal
// 6: Rotate 90° CW
// 7: Rotate 90° CCW + flip horizontal
// 8: Rotate 90° CCW
func applyOrientation(img image.Image, orientation int) image.Image {
	switch orientation {
	case 2:
		return imaging.FlipH(img)
	case 3:
		return imaging.Rotate180(img)
	case 4:
		return imaging.FlipV(img)
	case 5:
		return imaging.FlipH(imaging.Rotate270(img))
	case 6:
		return imaging.Rotate270(img)
	case 7:
		return imaging.FlipH(imaging.Rotate90(img))
	case 8:
		return imaging.Rotate90(img)
	default:
		return img
	}
}

// encodeImage encodes an image to bytes with the specified format and quality.
func encodeImage(img image.Image, format string, quality int) ([]byte, error) {
	var buf bytes.Buffer

	switch format {
	case "jpeg", "jpg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
	case "gif":
		if err := gif.Encode(&buf, img, nil); err != nil {
			return nil, err
		}
	case "webp":
		// nativewebp writes lossless VP8L using pure Go. Unlike the old JPEG
		// fallback, this keeps the encoded bytes consistent with the .webp
		// filename and image/webp metadata and preserves transparency.
		if err := nativewebp.Encode(&buf, img, nil); err != nil {
			return nil, err
		}
	default:
		// Default to JPEG
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
	}

	return buf.Bytes(), nil
}

// detectFormat detects the image format from raw bytes.
func detectFormat(data []byte) string {
	contentType := http.DetectContentType(data)
	// Explicitly reject TIFF (CVE-2023-36308 in disintegration/imaging)
	if strings.Contains(contentType, "tiff") {
		return ""
	}
	switch {
	case strings.Contains(contentType, "jpeg"):
		return "jpeg"
	case strings.Contains(contentType, "png"):
		return "png"
	case strings.Contains(contentType, "gif"):
		return "gif"
	case strings.Contains(contentType, "webp"):
		return "webp"
	default:
		return ""
	}
}

// detectFormatFromFilename extracts format from filename extension.
func detectFormatFromFilename(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".jpg", ".jpeg":
		return "jpeg"
	case ".png":
		return "png"
	case ".gif":
		return "gif"
	case ".webp":
		return "webp"
	default:
		return "jpeg"
	}
}

// formatToMimeType converts format string to MIME type.
func formatToMimeType(format string) string {
	switch format {
	case "jpeg", "jpg":
		return model.MimeTypeJPEG
	case "png":
		return model.MimeTypePNG
	case "gif":
		return model.MimeTypeGIF
	case "webp":
		return model.MimeTypeWebP
	default:
		return "application/octet-stream"
	}
}

// fitBounds returns the largest box, in the image's own aspect ratio, that
// satisfies every dimension cap.
//
// imaging.Fit alone is not enough: it bounds each side, but maxImagePixels
// constrains the area, and an image can sit inside 10000x10000 while still
// being over 50 MP (9422x6486 is 61 MP). Scaling by sqrt of the area ratio is
// what brings the pixel count under the cap.
func fitBounds(width, height int) (int, int) {
	scale := 1.0
	if s := float64(maxImageWidth) / float64(width); s < scale {
		scale = s
	}
	if s := float64(maxImageHeight) / float64(height); s < scale {
		scale = s
	}
	area := float64(width) * float64(height)
	if s := math.Sqrt(float64(maxImagePixels) / area); s < scale {
		scale = s
	}

	// Floor rather than round so rounding can never land back over a cap.
	w := int(math.Floor(float64(width) * scale))
	h := int(math.Floor(float64(height) * scale))
	return max(w, 1), max(h, 1)
}

// validateDecodable decides whether an image of these dimensions may be
// decoded, and whether it must be downscaled afterwards.
//
// It returns fit=true when the image is over the caps and the caller opted into
// downscaling. Without that opt-in the caps are hard limits, so untrusted
// uploads behave exactly as before.
func validateDecodable(width, height int, opts ProcessOptions) (fit bool, err error) {
	if width <= 0 || height <= 0 {
		return false, fmt.Errorf("%w: invalid image dimensions: %dx%d", ErrInvalidImage, width, height)
	}
	if err := validateImageDimensions(width, height); err == nil {
		return false, nil
	} else if !opts.DownscaleOversized {
		return false, err
	}
	if width > maxDecodableDimension || height > maxDecodableDimension {
		return false, fmt.Errorf("%w: image dimensions exceed maximum decodable: %dx%d (max %dx%d)", ErrInvalidImage,
			width, height, maxDecodableDimension, maxDecodableDimension)
	}
	if int64(width)*int64(height) > maxDecodablePixels {
		return false, fmt.Errorf("%w: image pixel count exceeds maximum decodable: %d (max %d)", ErrInvalidImage,
			int64(width)*int64(height), maxDecodablePixels)
	}
	return true, nil
}

func validateImageDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("%w: invalid image dimensions: %dx%d", ErrInvalidImage, width, height)
	}
	if width > maxImageWidth || height > maxImageHeight {
		return fmt.Errorf("%w: image dimensions exceed maximum allowed: %dx%d (max %dx%d)", ErrInvalidImage, width, height, maxImageWidth, maxImageHeight)
	}
	if int64(width)*int64(height) > maxImagePixels {
		return fmt.Errorf("%w: image pixel count exceeds maximum allowed: %d (max %d)", ErrInvalidImage, int64(width)*int64(height), maxImagePixels)
	}
	return nil
}

// saveImageFile creates the directory if needed and saves image data to a file.
// The filename is sanitized and the target directory is validated to be within uploadDir.
func (p *Processor) saveImageFile(subDir, filename string, data []byte) (string, error) {
	return p.saveImageFileWith(subDir, filename, data, (*os.Root).WriteFile, (*os.Root).Close)
}

// saveImageFileWith is the write seam used by tests to prove that a failed
// write cannot leave a partial image behind. Production always passes
// os.Root.WriteFile through saveImageFile.
func (p *Processor) saveImageFileWith(
	subDir, filename string,
	data []byte,
	writeFile func(*os.Root, string, []byte, os.FileMode) error,
	closeRoot func(*os.Root) error,
) (resultPath string, resultErr error) {
	if filename == "" || filename != filepath.Base(filename) || !fs.ValidPath(filename) {
		return "", fmt.Errorf("invalid filename")
	}
	relSubDir := filepath.ToSlash(subDir)
	if filepath.IsAbs(subDir) || relSubDir == "." || !fs.ValidPath(relSubDir) {
		return "", fmt.Errorf("invalid subdirectory path")
	}
	uploadRoot, err := openOrCreateUploadRoot(p.uploadDir)
	if err != nil {
		return "", err
	}
	canonicalUploadRoot := uploadRoot.Name()
	rootClosed := false
	defer func() {
		if !rootClosed {
			if closeErr := closeRoot(uploadRoot); closeErr != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("close uploads directory: %w", closeErr))
			}
		}
	}()

	_, statErr := uploadRoot.Stat(relSubDir)
	createdDir := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !createdDir {
		return "", fmt.Errorf("failed to inspect destination directory: %w", statErr)
	}
	if err := uploadRoot.MkdirAll(relSubDir, 0o750); err != nil {
		cleanupErr := cleanupFailedImageWrite(uploadRoot, "", relSubDir, createdDir)
		return "", errors.Join(fmt.Errorf("failed to create directory: %w", err), cleanupErr)
	}
	relFile := pathpkg.Join(relSubDir, filename)
	if err := writeFile(uploadRoot, relFile, data, 0o640); err != nil {
		cleanupErr := cleanupFailedImageWrite(uploadRoot, relFile, relSubDir, createdDir)
		return "", errors.Join(fmt.Errorf("failed to save image: %w", err), cleanupErr)
	}
	resultPath = filepath.Join(uploadRoot.Name(), filepath.FromSlash(relFile))
	if closeErr := closeRoot(uploadRoot); closeErr != nil {
		rootClosed = true
		cleanupRoot, openErr := openVerifiedUploadRootWithPolicy(canonicalUploadRoot, nil, true)
		var cleanupErr, cleanupCloseErr error
		if openErr == nil && cleanupRoot != nil {
			cleanupErr = cleanupFailedImageWrite(cleanupRoot, relFile, relSubDir, createdDir)
			cleanupCloseErr = cleanupRoot.Close()
		}
		return "", errors.Join(
			fmt.Errorf("close uploads directory: %w", closeErr),
			openErr,
			cleanupErr,
			cleanupCloseErr,
		)
	}
	rootClosed = true
	return resultPath, nil
}

// cleanupFailedImageWrite removes a possibly partial output file. When this
// call created the UUID directory, it removes that directory as well so a
// failed first write cannot accumulate empty media directories.
func cleanupFailedImageWrite(root *os.Root, filePath, targetDir string, createdDir bool) error {
	var cleanupErrors []error
	if filePath != "" {
		if err := root.Remove(filePath); err != nil && !os.IsNotExist(err) {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("remove partial image: %w", err))
		}
	}
	if createdDir {
		if err := root.RemoveAll(targetDir); err != nil && !os.IsNotExist(err) {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("remove partial image directory: %w", err))
		}
	}
	return errors.Join(cleanupErrors...)
}
