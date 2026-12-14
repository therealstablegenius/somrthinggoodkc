package main

// Minimal ISO-BMFF (fMP4/CMAF) reader: just what the LL-HLS packager needs.

import (
	"encoding/binary"
	"fmt"
)

type box struct {
	typ        string
	off, size  int // absolute offset and total size
	body, end  int // payload start / end
}

func readBoxes(b []byte, start, end int) []box {
	var out []box
	o := start
	for o+8 <= end {
		sz := int(binary.BigEndian.Uint32(b[o:]))
		typ := string(b[o+4 : o+8])
		hdr := 8
		if sz == 1 {
			if o+16 > end {
				break
			}
			sz = int(binary.BigEndian.Uint64(b[o+8:]))
			hdr = 16
		} else if sz == 0 {
			sz = end - o
		}
		if sz < hdr || o+sz > end {
			break // incomplete box (file still being written)
		}
		out = append(out, box{typ, o, sz, o + hdr, o + sz})
		o += sz
	}
	return out
}

func child(b []byte, parent box, typ string) (box, bool) {
	for _, c := range readBoxes(b, parent.body, parent.end) {
		if c.typ == typ {
			return c, true
		}
	}
	return box{}, false
}

// InitInfo is read from an init segment.
type InitInfo struct {
	Timescale uint32
	Codec     string // e.g. avc1.64001f or mp4a.40.2
	Width     int
	Height    int
	Audio     bool
}

func parseInit(b []byte) (InitInfo, error) {
	var ii InitInfo
	top := readBoxes(b, 0, len(b))
	var moov box
	found := false
	for _, x := range top {
		if x.typ == "moov" {
			moov, found = x, true
		}
	}
	if !found {
		return ii, fmt.Errorf("no moov")
	}
	trak, ok := child(b, moov, "trak")
	if !ok {
		return ii, fmt.Errorf("no trak")
	}
	mdia, _ := child(b, trak, "mdia")
	if mdhd, ok := child(b, mdia, "mdhd"); ok {
		v := b[mdhd.body]
		if v == 1 {
			ii.Timescale = binary.BigEndian.Uint32(b[mdhd.body+20:])
		} else {
			ii.Timescale = binary.BigEndian.Uint32(b[mdhd.body+12:])
		}
	}
	minf, _ := child(b, mdia, "minf")
	stbl, _ := child(b, minf, "stbl")
	stsd, ok := child(b, stbl, "stsd")
	if !ok {
		return ii, fmt.Errorf("no stsd")
	}
	entries := readBoxes(b, stsd.body+8, stsd.end)
	if len(entries) == 0 {
		return ii, fmt.Errorf("empty stsd")
	}
	e := entries[0]
	switch e.typ {
	case "avc1", "avc3":
		ii.Width = int(binary.BigEndian.Uint16(b[e.body+24:]))
		ii.Height = int(binary.BigEndian.Uint16(b[e.body+26:]))
		ii.Codec = e.typ
		for _, c := range readBoxes(b, e.body+78, e.end) {
			if c.typ == "avcC" && c.body+4 <= c.end {
				ii.Codec = fmt.Sprintf("%s.%02x%02x%02x", e.typ, b[c.body+1], b[c.body+2], b[c.body+3])
			}
		}
	case "mp4a":
		ii.Audio = true
		ii.Codec = "mp4a.40.2"
	default:
		ii.Codec = e.typ
	}
	return ii, nil
}

// Part is one CMAF chunk (moof+mdat) inside a segment file.
type Part struct {
	Off, Len    int
	Decode      uint64 // baseMediaDecodeTime, track timescale
	Dur         uint64 // track timescale
	Independent bool
	WallMs      int64 // producer reference time (prft), unix ms; 0 if absent
}

// parseParts returns the complete chunks in a (possibly still growing) segment.
// A leading styp, and the prft before each moof, are folded into that chunk's byte range.
func parseParts(b []byte) []Part {
	var parts []Part
	top := readBoxes(b, 0, len(b))
	start := 0
	var cur *Part
	for _, x := range top {
		switch x.typ {
		case "prft":
			if cur == nil {
				// prft belongs to the next moof; remember wallclock
				wall := prftMs(b, x)
				parts = append(parts, Part{Off: start, WallMs: wall})
				cur = &parts[len(parts)-1]
			}
		case "moof":
			if cur == nil {
				parts = append(parts, Part{Off: start})
				cur = &parts[len(parts)-1]
			}
			readMoof(b, x, cur)
		case "mdat":
			if cur != nil {
				cur.Len = x.end - cur.Off
				cur = nil
				start = x.end
			}
		}
	}
	// drop a trailing chunk whose mdat isn't complete yet
	if n := len(parts); n > 0 && parts[n-1].Len == 0 {
		parts = parts[:n-1]
	}
	return parts
}

func prftMs(b []byte, x box) int64 {
	if x.body+16 > x.end {
		return 0
	}
	ntp := binary.BigEndian.Uint64(b[x.body+8:])
	secs := int64(ntp>>32) - 2208988800
	frac := ntp & 0xffffffff
	return secs*1000 + int64(frac*1000>>32)
}

func readMoof(b []byte, moof box, p *Part) {
	traf, ok := child(b, moof, "traf")
	if !ok {
		return
	}
	var defDur, defFlags uint32
	if tfhd, ok := child(b, traf, "tfhd"); ok {
		flags := binary.BigEndian.Uint32(b[tfhd.body:]) & 0xffffff
		o := tfhd.body + 8 // version/flags + track_ID
		if flags&0x01 != 0 {
			o += 8
		}
		if flags&0x02 != 0 {
			o += 4
		}
		if flags&0x08 != 0 {
			defDur = binary.BigEndian.Uint32(b[o:])
			o += 4
		}
		if flags&0x10 != 0 {
			o += 4
		}
		if flags&0x20 != 0 {
			defFlags = binary.BigEndian.Uint32(b[o:])
		}
	}
	if tfdt, ok := child(b, traf, "tfdt"); ok {
		if b[tfdt.body] == 1 {
			p.Decode = binary.BigEndian.Uint64(b[tfdt.body+4:])
		} else {
			p.Decode = uint64(binary.BigEndian.Uint32(b[tfdt.body+4:]))
		}
	}
	trun, ok := child(b, traf, "trun")
	if !ok {
		return
	}
	flags := binary.BigEndian.Uint32(b[trun.body:]) & 0xffffff
	n := int(binary.BigEndian.Uint32(b[trun.body+4:]))
	o := trun.body + 8
	if flags&0x01 != 0 {
		o += 4
	}
	firstFlags, hasFirst := uint32(0), false
	if flags&0x04 != 0 {
		firstFlags, hasFirst = binary.BigEndian.Uint32(b[o:]), true
		o += 4
	}
	var total uint64
	for i := 0; i < n && o <= trun.end; i++ {
		d := defDur
		sf := defFlags
		if flags&0x100 != 0 {
			d = binary.BigEndian.Uint32(b[o:])
			o += 4
		}
		if flags&0x200 != 0 {
			o += 4
		}
		if flags&0x400 != 0 {
			sf = binary.BigEndian.Uint32(b[o:])
			o += 4
		}
		if flags&0x800 != 0 {
			o += 4
		}
		if i == 0 {
			if hasFirst {
				sf = firstFlags
			}
			p.Independent = (sf>>16)&1 == 0 // sample_is_non_sync_sample == 0
		}
		total += uint64(d)
	}
	p.Dur = total
}
