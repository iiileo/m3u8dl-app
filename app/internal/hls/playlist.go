package hls

import (
	"bufio"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type KeyMethod string

const (
	KeyNone    KeyMethod = "NONE"
	KeyAES128  KeyMethod = "AES-128"
	KeySample  KeyMethod = "SAMPLE-AES"
)

type Key struct {
	Method KeyMethod
	URI    string
	IV     []byte
}

type Segment struct {
	URI      string
	Duration float64
	Seq      int
	Key      *Key
	MapURI   string
}

type Variant struct {
	URI        string
	Bandwidth  int
	Resolution string
	Name       string
}

type Playlist struct {
	IsMaster   bool
	MediaURL   string
	BaseURL    *url.URL
	Segments   []Segment
	Variants   []Variant
	MediaSeq   int
	TargetDur  float64
	MapURI     string
	HasEndList bool
}

func ParsePlaylist(content string, base *url.URL) (*Playlist, error) {
	p := &Playlist{BaseURL: base}
	scanner := bufio.NewScanner(strings.NewReader(content))
	var (
		expectURI   bool
		curDuration float64
		curKey      *Key
		curMap      string
		seq         int
		inHeader    = true
	)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if inHeader && !strings.HasPrefix(line, "#") {
			inHeader = false
		}
		if line == "#EXTM3U" {
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			p.IsMaster = true
			attrs := parseAttrs(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			v := Variant{
				Bandwidth:  atoi(attrs["BANDWIDTH"]),
				Resolution: attrs["RESOLUTION"],
				Name:       attrs["NAME"],
			}
			if !scanner.Scan() {
				return nil, fmt.Errorf("master playlist missing URI after STREAM-INF")
			}
			v.URI = resolveURL(base, strings.TrimSpace(scanner.Text()))
			p.Variants = append(p.Variants, v)
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:") {
			seq = atoi(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"))
			p.MediaSeq = seq
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-TARGETDURATION:") {
			p.TargetDur = atof(strings.TrimPrefix(line, "#EXT-X-TARGETDURATION:"))
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-KEY:") {
			attrs := parseAttrs(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			method := KeyMethod(attrs["METHOD"])
			if method == KeyNone || method == "" {
				curKey = nil
				continue
			}
			k := &Key{Method: method, URI: resolveURL(base, unquote(attrs["URI"]))}
			if iv := attrs["IV"]; iv != "" {
				raw, err := parseHexIV(iv)
				if err != nil {
					return nil, err
				}
				k.IV = raw
			}
			curKey = k
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			attrs := parseAttrs(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			curMap = resolveURL(base, unquote(attrs["URI"]))
			p.MapURI = curMap
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			part := strings.TrimPrefix(line, "#EXTINF:")
			if i := strings.IndexByte(part, ','); i >= 0 {
				part = part[:i]
			}
			curDuration = atof(part)
			expectURI = true
			continue
		}
		if line == "#EXT-X-ENDLIST" {
			p.HasEndList = true
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if expectURI || (!p.IsMaster && line != "") {
			seg := Segment{
				URI:      resolveURL(base, line),
				Duration: curDuration,
				Seq:      seq,
				Key:      cloneKey(curKey),
				MapURI:   curMap,
			}
			p.Segments = append(p.Segments, seg)
			seq++
			expectURI = false
			curDuration = 0
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if p.IsMaster && len(p.Variants) == 0 {
		return nil, fmt.Errorf("master playlist has no variants")
	}
	if !p.IsMaster && len(p.Segments) == 0 {
		return nil, fmt.Errorf("media playlist has no segments")
	}
	return p, nil
}

func (p *Playlist) BestVariant() *Variant {
	if len(p.Variants) == 0 {
		return nil
	}
	best := &p.Variants[0]
	for i := 1; i < len(p.Variants); i++ {
		if p.Variants[i].Bandwidth > best.Bandwidth {
			best = &p.Variants[i]
		}
	}
	return best
}

func parseAttrs(s string) map[string]string {
	out := make(map[string]string)
	for len(s) > 0 {
		s = strings.TrimLeft(s, " ,")
		if s == "" {
			break
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		key := s[:eq]
		rest := s[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			end := 1
			for end < len(rest) {
				if rest[end] == '"' && rest[end-1] != '\\' {
					break
				}
				end++
			}
			if end < len(rest) {
				val = rest[1:end]
				s = rest[end+1:]
			} else {
				val = rest[1:]
				s = ""
			}
		} else {
			comma := strings.IndexByte(rest, ',')
			if comma < 0 {
				val = rest
				s = ""
			} else {
				val = rest[:comma]
				s = rest[comma:]
			}
		}
		out[key] = val
	}
	return out
}

func resolveURL(base *url.URL, ref string) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	if base == nil || u.IsAbs() {
		return u.String()
	}
	return base.ResolveReference(u).String()
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func parseHexIV(s string) ([]byte, error) {
	s = strings.TrimPrefix(strings.ToLower(s), "0x")
	if len(s) != 32 {
		return nil, fmt.Errorf("invalid IV length: %s", s)
	}
	out := make([]byte, 16)
	for i := 0; i < 16; i++ {
		v, err := strconv.ParseUint(s[i*2:i*2+2], 16, 8)
		if err != nil {
			return nil, err
		}
		out[i] = byte(v)
	}
	return out, nil
}

func cloneKey(k *Key) *Key {
	if k == nil {
		return nil
	}
	c := *k
	if k.IV != nil {
		c.IV = append([]byte(nil), k.IV...)
	}
	return &c
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func atof(s string) float64 {
	n, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return n
}
