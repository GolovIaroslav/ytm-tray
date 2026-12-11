package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
)

// play starts pw-play (PipeWire) or paplay (PulseAudio) on a sound file.
func play(p string) {
	if exec.Command("pw-play", p).Start() != nil {
		exec.Command("paplay", p).Start()
	}
}

func playSound(name string) {
	play("/usr/share/sounds/freedesktop/stereo/" + name + ".oga")
}

// playDislike plays two falling tones, generated once into the cache dir.
// It needs no sound theme and does not sound like the error beep.
func playDislike() {
	p := filepath.Join(cacheDir, "dislike.wav")
	if _, err := os.Stat(p); err != nil {
		os.MkdirAll(cacheDir, 0o700)
		if os.WriteFile(p, toneWAV([]float64{440, 311}, 0.16), 0o600) != nil {
			return
		}
	}
	play(p)
}

// toneWAV builds a mono 16-bit WAV: each frequency plays for sec seconds
// with a short fade in and out so there are no clicks.
func toneWAV(freqs []float64, sec float64) []byte {
	const rate = 44100
	n := int(sec * rate)
	fade := rate / 100
	var pcm bytes.Buffer
	for _, f := range freqs {
		for i := 0; i < n; i++ {
			env := 1.0
			if i < fade {
				env = float64(i) / float64(fade)
			} else if i > n-fade {
				env = float64(n-i) / float64(fade)
			}
			v := 0.35 * env * math.Sin(2*math.Pi*f*float64(i)/rate)
			binary.Write(&pcm, binary.LittleEndian, int16(v*math.MaxInt16))
		}
	}
	var b bytes.Buffer
	size := uint32(pcm.Len())
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+size)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, struct {
		Size                   uint32
		Format, Channels       uint16
		Rate, ByteRate         uint32
		BlockAlign, BitsSample uint16
	}{16, 1, 1, rate, rate * 2, 2, 16})
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, size)
	b.Write(pcm.Bytes())
	return b.Bytes()
}
