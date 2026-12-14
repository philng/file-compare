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
	// Audio is the number of audio streams.
	Audio int
	// DolbyVision is the Dolby Vision profile, or 0 if there is none.
	DolbyVision int
	// MasteringDisplay and ContentLight are HDR10 static metadata in
	// SVT-AV1's svtav1-params syntax, empty when absent (see ProbeHDR10).
	MasteringDisplay string
	ContentLight     string
}

// HDR reports whether the video uses an HDR transfer function (PQ or HLG).
func (m *MediaInfo) HDR() bool {
	return m.ColorTransfer == "smpte2084" || m.ColorTransfer == "arib-std-b67"
}

type sideData struct {
	Type      string `json:"side_data_type"`
	DVProfile int    `json:"dv_profile"`
	// Mastering display metadata, as "num/den" strings.
	RedX   string `json:"red_x"`
	RedY   string `json:"red_y"`
	GreenX string `json:"green_x"`
	GreenY string `json:"green_y"`
	BlueX  string `json:"blue_x"`
	BlueY  string `json:"blue_y"`
	WhiteX string `json:"white_point_x"`
	WhiteY string `json:"white_point_y"`
	MinLum string `json:"min_luminance"`
	MaxLum string `json:"max_luminance"`
	// Content light level metadata.
	MaxContent int `json:"max_content"`
	MaxAverage int `json:"max_average"`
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
		SideData []sideData `json:"side_data_list"`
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
				info.applySideData(s.SideData)
			}
			videoN++
		case "audio":
			info.Audio++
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

func (m *MediaInfo) applySideData(list []sideData) {
	for _, d := range list {
		switch d.Type {
		case "DOVI configuration record":
			m.DolbyVision = max(d.DVProfile, 1)
		case "Mastering display metadata":
			if v := masteringDisplay(d); v != "" {
				m.MasteringDisplay = v
			}
		case "Content light level metadata":
			if d.MaxContent > 0 || d.MaxAverage > 0 {
				m.ContentLight = fmt.Sprintf("%d,%d", d.MaxContent, d.MaxAverage)
			}
		}
	}
}

// masteringDisplay formats the metadata as SVT-AV1 expects:
// G(x,y)B(x,y)R(x,y)WP(x,y)L(max,min).
func masteringDisplay(d sideData) string {
	vals := []string{d.GreenX, d.GreenY, d.BlueX, d.BlueY, d.RedX, d.RedY, d.WhiteX, d.WhiteY, d.MaxLum, d.MinLum}
	f := make([]float64, len(vals))
	for i, v := range vals {
		if v == "" {
			return ""
		}
		f[i] = parseRate(v)
		if f[i] == 0 && i < 9 { // min luminance may be 0
			return ""
		}
	}
	return fmt.Sprintf("G(%.4f,%.4f)B(%.4f,%.4f)R(%.4f,%.4f)WP(%.4f,%.4f)L(%.4f,%.4f)", f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8], f[9])
}

// ProbeHDR10 reads the HDR10 mastering display and content light metadata,
// which is usually stored on the first frame rather than the stream, and
// adds it to info.
func ProbeHDR10(ctx context.Context, ffprobe, path string, info *MediaInfo) error {
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", fmt.Sprintf("v:%d", info.VideoIndex),
		"-read_intervals", "%+#1", "-show_frames", "-print_format", "json", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffprobe failed reading HDR metadata: %s", firstLine(stderr.String(), err))
	}
	var out struct {
		Frames []struct {
			SideData []sideData `json:"side_data_list"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return fmt.Errorf("could not read ffprobe output: %w", err)
	}
	for _, f := range out.Frames {
		info.applySideData(f.SideData)
	}
	return nil
}
