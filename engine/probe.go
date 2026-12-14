package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// MediaInfo is what ffprobe reports about a video file, reduced to what
// the encoder needs.
type MediaInfo struct {
	Duration float64 // seconds, 0 if unknown
	// VideoIndex is the position of the main video stream among the file's
	// video streams (cover art is skipped), as used in -map 0:v:N.
	VideoIndex     int
	Codec          string // e.g. "h264", "hevc", "av1"
	Width, Height  int
	PixFmt         string
	FrameRate      float64 // frames per second, 0 if unknown
	ColorPrimaries string
	ColorTransfer  string
	ColorSpace     string
	// Subtitles lists the codec of each subtitle stream, in order.
	Subtitles []string
}

// HDR reports whether the video uses an HDR transfer function (PQ or HLG).
func (m *MediaInfo) HDR() bool {
	return m.ColorTransfer == "smpte2084" || m.ColorTransfer == "arib-std-b67"
}

type probeOutput struct {
	Streams []struct {
		CodecType      string `json:"codec_type"`
		CodecName      string `json:"codec_name"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		PixFmt         string `json:"pix_fmt"`
		AvgFrameRate   string `json:"avg_frame_rate"`
		RFrameRate     string `json:"r_frame_rate"`
		ColorPrimaries string `json:"color_primaries"`
		ColorTransfer  string `json:"color_transfer"`
		ColorSpace     string `json:"color_space"`
		Duration       string `json:"duration"`
		Disposition    struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// Probe runs ffprobe on path.
func Probe(ctx context.Context, ffprobe, path string) (*MediaInfo, error) {
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("ffprobe failed: %s", firstLine(stderr.String(), err))
	}
	return parseProbe(stdout.Bytes())
}

func parseProbe(b []byte) (*MediaInfo, error) {
	var p probeOutput
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("could not read ffprobe output: %w", err)
	}
	info := &MediaInfo{VideoIndex: -1}
	info.Duration, _ = strconv.ParseFloat(p.Format.Duration, 64)
	videoN := 0
	for _, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if info.VideoIndex < 0 && s.Disposition.AttachedPic == 0 {
				info.VideoIndex = videoN
				info.Codec = s.CodecName
				info.Width, info.Height = s.Width, s.Height
				info.PixFmt = s.PixFmt
				info.FrameRate = parseRate(s.AvgFrameRate)
				if info.FrameRate == 0 {
					info.FrameRate = parseRate(s.RFrameRate)
				}
				info.ColorPrimaries = known(s.ColorPrimaries)
				info.ColorTransfer = known(s.ColorTransfer)
				info.ColorSpace = known(s.ColorSpace)
				if info.Duration == 0 {
					info.Duration, _ = strconv.ParseFloat(s.Duration, 64)
				}
			}
			videoN++
		case "subtitle":
			info.Subtitles = append(info.Subtitles, s.CodecName)
		}
	}
	if info.VideoIndex < 0 {
		return nil, fmt.Errorf("no video stream found")
	}
	return info, nil
}

func known(s string) string {
	if s == "unknown" || s == "unspecified" || s == "reserved" {
		return ""
	}
	return s
}

func parseRate(s string) float64 {
	num, den, ok := strings.Cut(s, "/")
	n, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0
	}
	if !ok {
		return n
	}
	d, err := strconv.ParseFloat(den, 64)
	if err != nil || d == 0 {
		return 0
	}
	return n / d
}

// firstLine returns the most useful line of a tool's error output.
func firstLine(stderr string, err error) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return err.Error()
}
