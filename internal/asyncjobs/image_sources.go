package asyncjobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image/png"
	"math"
)

type ImageReference struct {
	ID  string `json:"artifact_id"`
	Key string `json:"artifact_key"`
}

// Snapshot authorized bytes before enqueue. A queued job needs neither the
// capability nor a still-live copy of the source artifact after acceptance.
func (m *Manager) imageSource(ctx context.Context, ref ImageReference) (string, int, int, error) {
	owner, e := ArtifactOwner(ref.Key)
	if e != nil {
		return "", 0, 0, ErrArtifactNotFound
	}
	var buf bytes.Buffer
	for {
		chunk, e := m.DownloadArtifact(ctx, owner, ref.ID, buf.Len())
		if e != nil {
			return "", 0, 0, e
		}
		if chunk.MIME != "image/png" || chunk.Size <= 0 || chunk.Size > MaxArtifactBytes || !chunk.ExpiresAt.After(m.now()) {
			return "", 0, 0, ErrArtifactInvalid
		}
		b, e := base64.StdEncoding.DecodeString(chunk.Data)
		if e != nil || len(b) == 0 || buf.Len()+len(b) > chunk.Size {
			return "", 0, 0, ErrArtifactInvalid
		}
		buf.Write(b)
		if chunk.Complete {
			sum := sha256.Sum256(buf.Bytes())
			if hex.EncodeToString(sum[:]) != chunk.SHA256 {
				return "", 0, 0, ErrArtifactInvalid
			}
			break
		}
	}
	cfg, e := png.DecodeConfig(bytes.NewReader(buf.Bytes()))
	if e != nil || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width%8 != 0 || cfg.Height%8 != 0 {
		return "", 0, 0, ErrArtifactInvalid
	}
	if _, e := png.Decode(bytes.NewReader(buf.Bytes())); e != nil {
		return "", 0, 0, ErrArtifactInvalid
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), cfg.Width, cfg.Height, nil
}

func (m *Manager) addImageSources(ctx context.Context, in ImageInput, body map[string]any) error {
	if in.InitImage == nil {
		if in.MaskImage != nil || in.Denoise != nil {
			return ErrInvalidInput
		}
		return nil
	}
	if d := in.Denoise; d != nil {
		if math.IsNaN(*d) || math.IsInf(*d, 0) || *d < 0 || *d > 1 {
			return ErrInvalidInput
		}
		body["denoise"] = *d
	}
	src, w, h, e := m.imageSource(ctx, *in.InitImage)
	if e != nil {
		return e
	}
	if (in.Width != nil && *in.Width != w) || (in.Height != nil && *in.Height != h) {
		return ErrInvalidInput
	}
	body["init_png"] = src
	body["width"] = w
	body["height"] = h
	if in.MaskImage != nil {
		mask, mw, mh, e := m.imageSource(ctx, *in.MaskImage)
		if e != nil {
			return e
		}
		if mw != w || mh != h {
			return ErrInvalidInput
		}
		body["mask_png"] = mask
	}
	return nil
}
