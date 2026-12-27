package main

// The bytes a run hands back.
//
// Images and audio are real, decodable files: a PNG drawn with the standard library's encoder, a
// WAV written from a sine. That matters more than it sounds — the canvas decodes and displays
// whatever a run returns, so a fake that answers with the four bytes "PNG" produces a pipeline
// that is green right up to the point where a person looks at the screen. A generated picture
// also shifts with the step, so a preview that is genuinely moving is visibly moving rather than
// a still image being re-sent.
//
// Video is the one honest gap. There is no MP4 encoder in the standard library, and writing one
// is not what a test double is for, so a video run returns a placeholder that carries the right
// name, the right content type and a plausible container header — enough for every server-side
// path (upload, run, progress, download, storage, API shape) and not enough for a player to open.
// Pass `-video-file` a real clip and the fake serves those bytes instead, which is the escape
// hatch for the days a video has to be seen rather than counted.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path"
	"sort"
	"strings"
)

// previewSize keeps preview frames small: they travel as base64 over a websocket on every step,
// and a 1024px JPEG per step is a lot of bytes to push for a thumbnail.
const previewSize = 320

// renderImage draws one frame. `step` and `total` shape the progress bar and the gradient, so
// consecutive frames differ and a moving preview is obvious.
func renderImage(step, total int, label string) []byte {
	width, height := 640, 640
	if total <= 0 {
		total = 1
	}
	fraction := float64(step) / float64(total)

	base := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			// A diagonal gradient whose phase follows the step, so the frame drifts rather than
			// flickers. Values are deliberately muted: a preview is a progress indicator, not art.
			phase := float64(x)/float64(width)*0.5 + float64(y)/float64(height)*0.5 + fraction
			red := uint8(28 + 90*math.Sin(phase*math.Pi)*math.Sin(phase*math.Pi))
			green := uint8(40 + 120*fraction)
			blue := uint8(60 + 150*(1-fraction))
			base.Set(x, y, color.RGBA{red, green, blue, 255})
		}
	}

	// A one-pixel border and a progress bar along the bottom. Both are here so that a frame which
	// arrives twice, or out of order, or from the wrong prompt, is still recognisably wrong.
	border := color.RGBA{18, 18, 18, 255}
	fillRect(base, 0, 0, width, 1, border)
	fillRect(base, 0, height-1, width, 1, border)
	fillRect(base, 0, 0, 1, height, border)
	fillRect(base, width-1, 0, 1, height, border)

	const barHeight = 20
	barTop := height - 24
	fillRect(base, 12, barTop, width-24, barHeight, color.RGBA{18, 18, 18, 255})
	filled := int(float64(width-24) * fraction)
	fillRect(base, 12, barTop, filled, barHeight, color.RGBA{255, 200, 40, 255})

	// The step counter, drawn as a blocky grid: no font is available without dragging a TTF in, and
	// a number legible enough to read at a glance is all a preview needs.
	drawDigits(base, 20, 20, fmt.Sprintf("step %d/%d", step, total))
	if label != "" {
		drawDigits(base, 20, 20+6*drawDigitScale, label)
	}

	var out bytes.Buffer
	if err := png.Encode(&out, base); err != nil {
		return nil
	}
	return out.Bytes()
}

// fillRect paints an axis-aligned rectangle, clipped to the image.
func fillRect(img *image.RGBA, x, y, width, height int, shade color.RGBA) {
	bounds := img.Bounds()
	for row := y; row < y+height; row++ {
		if row < 0 || row >= bounds.Dy() {
			continue
		}
		for column := x; column < x+width; column++ {
			if column < 0 || column >= bounds.Dx() {
				continue
			}
			img.Set(column, row, shade)
		}
	}
}

// drawDigitScale is how many screen pixels one cell of the 3x5 character grid covers.
const drawDigitScale = 4

// drawDigits renders text with a 3x5 pixel grid per character, scaled up. It exists because the
// standard library has no font rasteriser, and a preview with no numbers in it cannot be used to
// tell whether the step counter is moving.
func drawDigits(img *image.RGBA, x, y int, text string) {
	const scale = drawDigitScale
	glyphs := map[rune][]string{
		'0': {"111", "101", "101", "101", "111"}, '1': {"010", "110", "010", "010", "111"},
		'2': {"111", "001", "111", "100", "111"}, '3': {"111", "001", "111", "001", "111"},
		'4': {"101", "101", "111", "001", "001"}, '5': {"111", "100", "111", "001", "111"},
		'6': {"111", "100", "111", "101", "111"}, '7': {"111", "001", "001", "001", "001"},
		'8': {"111", "101", "111", "101", "111"}, '9': {"111", "101", "111", "001", "111"},
		'a': {"000", "111", "101", "101", "111"}, 'b': {"000", "110", "111", "101", "111"},
		'c': {"000", "101", "101", "101", "011"}, 'd': {"000", "011", "101", "101", "111"},
		'e': {"000", "111", "111", "100", "111"}, 'f': {"000", "111", "110", "100", "100"},
		'g': {"000", "111", "101", "001", "111"}, 'h': {"000", "101", "111", "101", "101"},
		'i': {"000", "010", "010", "010", "010"}, 'j': {"000", "001", "001", "101", "010"},
		'k': {"000", "101", "110", "110", "101"}, 'l': {"000", "100", "100", "100", "111"},
		'm': {"000", "111", "111", "101", "101"}, 'n': {"000", "110", "101", "101", "101"},
		'o': {"000", "111", "101", "101", "111"}, 'p': {"000", "111", "111", "100", "100"},
		'q': {"000", "111", "101", "011", "001"}, 'r': {"000", "101", "111", "110", "101"},
		's': {"000", "111", "110", "011", "111"}, 't': {"000", "111", "010", "010", "111"},
		'u': {"000", "101", "101", "101", "111"}, 'v': {"000", "101", "101", "101", "010"},
		'w': {"000", "101", "101", "111", "111"}, 'x': {"000", "101", "010", "010", "101"},
		'y': {"000", "101", "101", "001", "111"}, 'z': {"000", "111", "001", "110", "111"},
		'/': {"001", "001", "010", "100", "100"}, '-': {"000", "000", "111", "000", "000"},
		' ': {"000", "000", "000", "000", "000"}, '.': {"000", "000", "000", "000", "010"},
		':': {"000", "010", "000", "010", "000"}, '_': {"000", "000", "000", "000", "111"},
	}
	ink := color.RGBA{250, 250, 250, 255}
	cursor := x
	for _, r := range strings.ToLower(text) {
		glyph, ok := glyphs[r]
		if !ok {
			cursor += (3 + 1) * scale
			continue
		}
		for row, line := range glyph {
			for column, cell := range line {
				if cell != '1' {
					continue
				}
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						px, py := cursor+column*scale+dx, y+row*scale+dy
						if px < img.Bounds().Dx() && py < img.Bounds().Dy() {
							img.Set(px, py, ink)
						}
					}
				}
			}
		}
		cursor += (3 + 1) * scale
	}
}

// renderWAV synthesises a short tone. It is a real RIFF/PCM file, so a run that produces audio
// can be played rather than merely counted.
func renderWAV(seconds int) []byte {
	const (
		sampleRate = 8000
		channels   = 1
		bits       = 16
	)
	frames := seconds * sampleRate
	data := make([]byte, frames*channels*bits/8)
	for i := 0; i < frames; i++ {
		// A slow sweep rather than a steady tone: a click is easier to hear the end of, which is
		// the point of an audio test artifact.
		value := math.Sin(2*math.Pi*float64(220+i/50)*float64(i)/float64(sampleRate)) * 0.3
		fade := 1.0
		if remaining := frames - i; remaining < 800 {
			fade = float64(remaining) / 800
		}
		sample := int16(value * fade * 32767)
		binary.LittleEndian.PutUint16(data[i*2:], uint16(sample))
	}

	var out bytes.Buffer
	writeString(&out, "RIFF")
	writeUint32LE(&out, uint32(36+len(data)))
	writeString(&out, "WAVE")
	writeString(&out, "fmt ")
	writeUint32LE(&out, 16)
	writeUint16LE(&out, 1) // PCM
	writeUint16LE(&out, channels)
	writeUint32LE(&out, sampleRate)
	writeUint32LE(&out, sampleRate*channels*bits/8)
	writeUint16LE(&out, channels*bits/8)
	writeUint16LE(&out, bits)
	writeString(&out, "data")
	writeUint32LE(&out, uint32(len(data)))
	out.Write(data)
	return out.Bytes()
}

// placeholderVideo returns the bytes a video run serves when no `-video-file` was given.
//
// It is a container header and an explanatory `free` box, not a stream: a player will not open it,
// and the fake's banner says so. What it is for is every check that happens before a player.
func placeholderVideo(filename string) []byte {
	note := fmt.Sprintf(
		"fakecomfy placeholder for %s: no MP4 encoder in the standard library, so this carries a "+
			"container header and no video stream. Start the fake with -video-file to serve a real clip.",
		filename)

	var out bytes.Buffer
	writeBox(&out, "ftyp", []byte("isomiso2mp41"))
	writeBox(&out, "free", []byte(note))
	return out.Bytes()
}

func writeBox(out *bytes.Buffer, kind string, payload []byte) {
	length := uint32(8 + len(payload))
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], length)
	out.Write(header[:])
	writeString(out, kind)
	out.Write(payload)
}

func writeString(out *bytes.Buffer, value string) { out.WriteString(value) }

// The two containers this file writes disagree about byte order, and getting it wrong is silent: a
// WAV with big-endian fields is still a RIFF file, so it downloads, is served with the right content
// type and fails only when a decoder reads the format tag. Hence two named helpers rather than one
// that callers have to remember.

// writeUint32LE writes a little-endian word, which is what every RIFF field is.
func writeUint32LE(out *bytes.Buffer, value uint32) {
	var buffer [4]byte
	binary.LittleEndian.PutUint32(buffer[:], value)
	out.Write(buffer[:])
}

// writeUint16LE writes a little-endian half word, for the WAV's channel count and bit depth.
func writeUint16LE(out *bytes.Buffer, value uint16) {
	var buffer [2]byte
	binary.LittleEndian.PutUint16(buffer[:], value)
	out.Write(buffer[:])
}

// mediaKind is the artifact a run produces, and the three things the fake knows how to make.
type mediaKind string

const (
	kindImage mediaKind = "image"
	kindVideo mediaKind = "video"
	kindAudio mediaKind = "audio"
)

// kindForGraph reads the artifact off the graph's own save node, which is what lets one fake serve
// the image, video and audio workflows without being told which is which. The node names are the
// ones the shipped graphs use plus the common alternatives a hand-written graph reaches for.
func kindForGraph(graph map[string]any) mediaKind {
	saveNodes := map[string]mediaKind{
		"SaveImage": kindImage, "ImageSave": kindImage, "PreviewImage": kindImage,
		"SaveAnimatedPNG": kindImage, "SaveWEBM": kindVideo,
		"VHS_VideoCombine": kindVideo, "SaveVideo": kindVideo, "SaveVideoWithAudio": kindVideo,
		"SaveMP4": kindVideo, "SaveWebM": kindVideo, "SaveAnimatedWEBP": kindVideo,
		"SaveAudioAdvanced": kindAudio, "SaveAudio": kindAudio, "SaveMP3": kindAudio,
		"SaveFLAC": kindAudio, "SaveWAV": kindAudio,
	}
	// Node ids are sorted so a graph with two save nodes always answers the same way.
	ids := make([]string, 0, len(graph))
	for id := range graph {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		node, ok := graph[id].(map[string]any)
		if !ok {
			continue
		}
		classType, _ := node["class_type"].(string)
		if kind, ok := saveNodes[classType]; ok {
			return kind
		}
	}
	return kindImage
}

// fileExtension is the filename suffix and content type one kind is served as.
func (k mediaKind) fileExtension() (string, string) {
	switch k {
	case kindVideo:
		return ".mp4", "video/mp4"
	case kindAudio:
		return ".wav", "audio/wav"
	default:
		return ".png", "image/png"
	}
}

// render produces the bytes for one kind. `prefix` is the graph's filename_prefix, so the name a
// run writes looks like the one ComfyUI would have written.
func (k mediaKind) render(prefix string, step, total int, override string) []byte {
	if override != "" {
		if data, err := os.ReadFile(override); err == nil {
			return data
		}
	}
	switch k {
	case kindVideo:
		return placeholderVideo(path.Base(prefix))
	case kindAudio:
		return renderWAV(2)
	default:
		data := renderImage(step, total, string(k))
		if data == nil {
			return nil
		}
		return data
	}
}
