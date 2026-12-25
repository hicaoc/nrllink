package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/pion/opus"
)

const (
	opusBrowserSampleRate = 8000
	opusBrowserChannels   = 1
	// Opus permits packets up to 120 ms. At 8 kHz that is 960 samples.
	opusMaxOutputSamples = opusBrowserSampleRate * 120 / 1000
	// Bound decoder state retained for speakers multiplexed by one relay device.
	opusMaxStreamsPerDevice = 256
)

// nrlOpusDecoder owns the state and scratch space for one logical Opus stream.
// Opus decoding is stateful, so packets from different speakers must not share it.
type nrlOpusDecoder struct {
	mu      sync.Mutex
	decoder opus.Decoder
	pcm     []int16
	lastUse time.Time
}

func newNRLOpusDecoder() (*nrlOpusDecoder, error) {
	decoder, err := opus.NewDecoderWithOutput(opusBrowserSampleRate, opusBrowserChannels)
	if err != nil {
		return nil, err
	}
	return &nrlOpusDecoder{
		decoder: decoder,
		pcm:     make([]int16, opusMaxOutputSamples),
	}, nil
}

func (d *nrlOpusDecoder) decodePCM(packet []byte, timestamp time.Time) ([]int16, error) {
	if len(packet) == 0 {
		return nil, errors.New("empty Opus packet")
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.lastUse.IsZero() && timestamp.Sub(d.lastUse) > time.Second {
		if err := d.decoder.Init(opusBrowserSampleRate, opusBrowserChannels); err != nil {
			return nil, err
		}
	}
	d.lastUse = timestamp

	sampleCount, err := d.decoder.DecodeToInt16(packet, d.pcm)
	if err != nil {
		return nil, err
	}
	if sampleCount <= 0 || sampleCount > len(d.pcm) {
		return nil, fmt.Errorf("invalid decoded sample count %d", sampleCount)
	}

	return append([]int16(nil), d.pcm[:sampleCount]...), nil
}

func (d *deviceInfo) opusDecoderFor(streamKey string) (*nrlOpusDecoder, error) {
	d.opusMu.Lock()
	defer d.opusMu.Unlock()

	if decoder := d.opusDecoders[streamKey]; decoder != nil {
		return decoder, nil
	}
	decoder, err := newNRLOpusDecoder()
	if err != nil {
		return nil, err
	}
	if d.opusDecoders == nil {
		d.opusDecoders = make(map[string]*nrlOpusDecoder)
	}
	if len(d.opusDecoders) >= opusMaxStreamsPerDevice {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for key, dec := range d.opusDecoders {
			dec.mu.Lock()
			lu := dec.lastUse
			dec.mu.Unlock()
			if first || lu.Before(oldestTime) {
				first = false
				oldestKey = key
				oldestTime = lu
			}
		}
		if oldestKey != "" {
			delete(d.opusDecoders, oldestKey)
		}
	}
	d.opusDecoders[streamKey] = decoder
	return decoder, nil
}

func opusStreamKey(nrl *NRL21packet) string {
	if nrl.OriginalCallsign != "" {
		return nrl.OriginalCallsign + "-" + strconv.Itoa(int(nrl.OriginalSSID))
	}
	return nrl.CallSign + "-" + strconv.Itoa(int(nrl.SSID))
}

// nrlVoiceToPCM returns 8 kHz mono PCM without changing the original NRL
// payload. Type 1 A-law is decoded; type 8 is decoded and resampled directly
// to the mixer's sample rate by the Opus decoder.
func nrlVoiceToPCM(dev *deviceInfo, nrl *NRL21packet) ([]int16, error) {
	if dev == nil || nrl == nil {
		return nil, errors.New("missing device or NRL packet")
	}
	switch nrl.Type {
	case 1, 9:
		return g711ToPCM(nrl.DATA), nil
	case 8:
		decoder, err := dev.opusDecoderFor(opusStreamKey(nrl))
		if err != nil {
			return nil, err
		}
		return decoder.decodePCM(nrl.DATA, nrl.timeStamp)
	default:
		return nil, fmt.Errorf("unsupported voice type %d", nrl.Type)
	}
}

// ensureVoicePCM lazily decodes and caches 8 kHz mono PCM on the packet so
// rooms without conference mixing, web listeners, or legacy G.711 devices
// avoid decoding overhead on the hot path.
func ensureVoicePCM(dev *deviceInfo, nrl *NRL21packet) ([]int16, error) {
	if nrl == nil {
		return nil, errors.New("missing NRL packet")
	}
	if len(nrl.webPCM) > 0 {
		return nrl.webPCM, nil
	}
	if nrl.webPCMDecoded {
		return nrl.webPCM, nrl.webPCMErr
	}
	nrl.webPCMDecoded = true
	pcm, err := nrlVoiceToPCM(dev, nrl)
	nrl.webPCM = pcm
	nrl.webPCMErr = err
	if err != nil && nrl.Type == 8 {
		log.Printf("decode opus voice failed: %s-%d count=%d: %v", nrl.CallSign, nrl.SSID, nrl.Count, err)
	}
	return pcm, err
}

func g711ToPCM(g711 []byte) []int16 {
	pcm := make([]int16, len(g711))
	for i, sample := range g711 {
		pcm[i] = alaw2linear(sample)
	}
	return pcm
}

func pcmToG711(pcm []int16) []byte {
	g711 := make([]byte, len(pcm))
	for i, sample := range pcm {
		g711[i] = Linear2Alaw(sample)
	}
	return g711
}

// These legacy hardware models only understand NRL type 1 (G.711 A-law).
func requiresG711Voice(devModel byte) bool {
	switch devModel {
	case 1, 2, 3, 8, 9, 17, 26, 35:
		return true
	default:
		return false
	}
}

// voicePacketForRecipient keeps native Opus forwarding for capable devices and
// rewrites only the payload/type/length for a legacy destination. All routing,
// speaker identity, counter and server-interconnect extension fields remain intact.
func voicePacketForRecipient(nrl *NRL21packet, packet []byte, recipient *deviceInfo) ([]byte, error) {
	if nrl == nil || recipient == nil {
		return nil, errors.New("missing voice packet or recipient")
	}
	if nrl.Type != 8 || !requiresG711Voice(recipient.getDevModel()) {
		return packet, nil
	}
	if len(nrl.legacyG711) == 0 {
		if len(nrl.webPCM) == 0 {
			return nil, errors.New("Opus packet has no decoded PCM for legacy recipient")
		}
		nrl.legacyG711 = pcmToG711(nrl.webPCM)
	}
	return replaceNRLVoicePayload(packet, 1, nrl.legacyG711)
}

// voicePacketSelector caches the converted packet for one forwarding pass, so
// a room with several legacy listeners pays for only one packet allocation.
func voicePacketSelector(nrl *NRL21packet, packet []byte) func(*deviceInfo) ([]byte, error) {
	return voicePacketSelectorForSender(nil, nrl, packet)
}

// voicePacketSelectorForSender lazily decodes Opus PCM only when a legacy
// G.711 recipient is encountered, then caches the transcoded packet for the
// rest of the forwarding pass.
func voicePacketSelectorForSender(sender *deviceInfo, nrl *NRL21packet, packet []byte) func(*deviceInfo) ([]byte, error) {
	var legacyPacket []byte
	var legacyErr error
	return func(recipient *deviceInfo) ([]byte, error) {
		if nrl == nil || recipient == nil {
			return nil, errors.New("missing voice packet or recipient")
		}
		if nrl.Type != 8 || !requiresG711Voice(recipient.getDevModel()) {
			return packet, nil
		}
		if legacyPacket == nil && legacyErr == nil {
			if sender != nil && len(nrl.webPCM) == 0 {
				if _, err := ensureVoicePCM(sender, nrl); err != nil {
					legacyErr = err
					return nil, err
				}
			}
			legacyPacket, legacyErr = voicePacketForRecipient(nrl, packet, recipient)
		}
		return legacyPacket, legacyErr
	}
}

func replaceNRLVoicePayload(packet []byte, packetType byte, payload []byte) ([]byte, error) {
	const nrlHeaderSize = 48
	if len(packet) < nrlHeaderSize {
		return nil, fmt.Errorf("NRL packet too short: %d", len(packet))
	}
	if len(payload) == 0 {
		return nil, errors.New("empty replacement voice payload")
	}
	totalSize := nrlHeaderSize + len(payload)
	if totalSize > int(^uint16(0)) {
		return nil, fmt.Errorf("NRL packet too large: %d", totalSize)
	}

	out := make([]byte, totalSize)
	copy(out[:nrlHeaderSize], packet[:nrlHeaderSize])
	binary.BigEndian.PutUint16(out[4:6], uint16(totalSize))
	out[20] = packetType
	copy(out[nrlHeaderSize:], payload)
	return out, nil
}
