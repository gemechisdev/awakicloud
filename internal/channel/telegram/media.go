package telegram

import (
	"context"
	"fmt"
	"github.com/gemechischala/awaki/internal/transport"

	"github.com/go-telegram/bot/models"
)

func (c *Channel) downloadMedia(ctx context.Context, fileID string, fileSize, maxSize int64, filename, mime string) ([]transport.Attachment, error) {
	if fileSize > maxSize {
		return nil, fmt.Errorf("file too large (%d bytes)", fileSize)
	}
	data, err := c.client.DownloadFile(ctx, fileID)
	if err != nil {
		return nil, err
	}
	return []transport.Attachment{{Filename: filename, MimeType: mime, Data: data}}, nil
}

// effectiveLimit picks the cap for a file class: the class-specific limit
// (text/images stay small) or the raised large-file limit when MTProto is
// enabled — the MTProto bridge makes big generic files downloadable.
func effectiveLimit(classLimit int64) int64 {
	if classLimit == maxGenericFileSize {
		// Generic files ride the MTProto bridge when installed.
		return largeFileLimit
	}
	return classLimit
}

func (c *Channel) processDocument(ctx context.Context, doc *models.Document) ([]transport.Attachment, error) {
	mime := doc.MimeType

	// Archives are kept intact like any other document. The agent decides
	// whether to extract, merge, or leave them. Never auto-flatten into
	// individual text/image attachments.
	if isArchiveZip(mime, doc.FileName) {
		limit := effectiveLimit(maxGenericFileSize)
		if doc.FileSize > limit {
			return nil, fmt.Errorf("zip file too large (%d bytes)", doc.FileSize)
		}
		return c.downloadMedia(ctx, doc.FileID, doc.FileSize, limit, doc.FileName, "application/zip")
	}

	if isArchiveTarGz(mime, doc.FileName) {
		limit := effectiveLimit(maxGenericFileSize)
		if doc.FileSize > limit {
			return nil, fmt.Errorf("tar.gz file too large (%d bytes)", doc.FileSize)
		}
		return c.downloadMedia(ctx, doc.FileID, doc.FileSize, limit, doc.FileName, "application/gzip")
	}

	if isImageMIME(mime) {
		return c.downloadMedia(ctx, doc.FileID, doc.FileSize, maxImageFileSize, doc.FileName, mime)
	}

	if isTextMIME(mime) || mime == "" || mime == "application/octet-stream" {
		// Empty/unknown MIME often means a big binary the user expects to
		// work with; give it the large-file limit instead of 512 KB.
		if mime == "" || mime == "application/octet-stream" {
			limit := effectiveLimit(maxGenericFileSize)
			if doc.FileSize > limit {
				return nil, fmt.Errorf("file too large (%d bytes)", doc.FileSize)
			}
			return c.downloadMedia(ctx, doc.FileID, doc.FileSize, limit, doc.FileName, mime)
		}
		return c.downloadMedia(ctx, doc.FileID, doc.FileSize, maxTextFileSize, doc.FileName, "text/plain")
	}

	limit := effectiveLimit(maxGenericFileSize)
	return c.downloadMedia(ctx, doc.FileID, doc.FileSize, limit, doc.FileName, mime)
}

func (c *Channel) processPhoto(ctx context.Context, photos []models.PhotoSize) ([]transport.Attachment, error) {
	if len(photos) == 0 {
		return nil, nil
	}
	largest := photos[len(photos)-1]
	return c.downloadMedia(ctx, largest.FileID, int64(largest.FileSize), maxImageFileSize, "photo.jpg", "image/jpeg")
}

func (c *Channel) processAudio(ctx context.Context, audio *models.Audio) ([]transport.Attachment, error) {
	filename := audio.FileName
	if filename == "" {
		filename = "audio.mp3"
	}
	mime := audio.MimeType
	if mime == "" {
		mime = "audio/mpeg"
	}
	return c.downloadMedia(ctx, audio.FileID, audio.FileSize, effectiveLimit(maxGenericFileSize), filename, mime)
}

func (c *Channel) processVoice(ctx context.Context, voice *models.Voice) ([]transport.Attachment, error) {
	mime := voice.MimeType
	if mime == "" {
		mime = "audio/ogg"
	}
	return c.downloadMedia(ctx, voice.FileID, voice.FileSize, effectiveLimit(maxGenericFileSize), "voice.ogg", mime)
}

func (c *Channel) processVideo(ctx context.Context, video *models.Video) ([]transport.Attachment, error) {
	mime := video.MimeType
	if mime == "" {
		mime = "video/mp4"
	}
	filename := video.FileName
	if filename == "" {
		filename = "video.mp4"
	}
	return c.downloadMedia(ctx, video.FileID, video.FileSize, effectiveLimit(maxGenericFileSize), filename, mime)
}

func (c *Channel) processVideoNote(ctx context.Context, vn *models.VideoNote) ([]transport.Attachment, error) {
	return c.downloadMedia(ctx, vn.FileID, int64(vn.FileSize), effectiveLimit(maxGenericFileSize), "videonote.mp4", "video/mp4")
}

func (c *Channel) processAnimation(ctx context.Context, anim *models.Animation) ([]transport.Attachment, error) {
	filename := anim.FileName
	if filename == "" {
		filename = "animation.mp4"
	}
	mime := anim.MimeType
	if mime == "" {
		mime = "video/mp4"
	}
	return c.downloadMedia(ctx, anim.FileID, anim.FileSize, effectiveLimit(maxGenericFileSize), filename, mime)
}

func (c *Channel) processSticker(ctx context.Context, sticker *models.Sticker) ([]transport.Attachment, error) {
	return c.downloadMedia(ctx, sticker.FileID, int64(sticker.FileSize), maxImageFileSize, "sticker.webp", "image/webp")
}
