// Package snmp implements a minimal SNMPv2c client sufficient for
// walking the BRIDGE-MIB (MAC address table) and IF-MIB (interface
// names) on managed switches.
//
// This is NOT a general-purpose SNMP library. We implement exactly:
//   - GetNext (for walking small tables)
//   - GetBulk (for walking large tables efficiently)
//   - BER/DER encoding/decoding for the subset of ASN.1 types we need
//
// No CGO, no external dependencies, cross-compiles cleanly for FreeBSD.
package snmp

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"net"
	"time"
)

// ---- ASN.1 / BER constants ------------------------------------------------

const (
	tagInteger     = 0x02
	tagOctetString = 0x04
	tagNull        = 0x05
	tagOID         = 0x06
	tagSequence    = 0x30
	// SNMP-specific
	tagGetNextPDU  = 0xA1
	tagGetBulkPDU  = 0xA5
	tagResponsePDU = 0xA2
	// Error status
	tagNoSuchObject   = 0x80
	tagNoSuchInstance = 0x81
	tagEndOfMibView   = 0x82
)

// OID is a sequence of sub-identifiers.
type OID []uint32

// ParseOID converts "1.3.6.1.2.1.2.2.1.2" to OID{1,3,6,1,2,1,2,2,1,2}.
func ParseOID(s string) (OID, error) {
	var oid OID
	for len(s) > 0 {
		var n uint32
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			n = n*10 + uint32(s[i]-'0')
			i++
		}
		if i == 0 {
			return nil, fmt.Errorf("invalid OID: %q", s)
		}
		oid = append(oid, n)
		s = s[i:]
		if len(s) > 0 && s[0] == '.' {
			s = s[1:]
		}
	}
	return oid, nil
}

func (o OID) String() string {
	s := ""
	for i, v := range o {
		if i > 0 {
			s += "."
		}
		s += fmt.Sprintf("%d", v)
	}
	return s
}

// HasPrefix returns true if o starts with prefix.
func (o OID) HasPrefix(prefix OID) bool {
	if len(o) < len(prefix) {
		return false
	}
	for i, v := range prefix {
		if o[i] != v {
			return false
		}
	}
	return true
}

// VarBind is one OID→value pair in an SNMP response.
type VarBind struct {
	OID   OID
	Type  byte
	Raw   []byte
	IntV  int64
	StrV  string
}

// Client is a minimal SNMPv2c client.
type Client struct {
	addr      string
	community string
	timeout   time.Duration
}

// NewClient creates an SNMP client.
func NewClient(host string, community string) *Client {
	return &Client{
		addr:      host + ":161",
		community: community,
		timeout:   3 * time.Second,
	}
}

// Walk performs an SNMP walk starting at rootOID using GetNext requests.
// Returns all VarBinds whose OIDs fall under rootOID.
func (c *Client) Walk(rootOID OID) ([]VarBind, error) {
	conn, err := net.DialTimeout("udp", c.addr, c.timeout)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", c.addr, err)
	}
	defer conn.Close()

	var results []VarBind
	current := rootOID

	for {
		if err := conn.SetDeadline(time.Now().Add(c.timeout)); err != nil {
			return results, err
		}

		reqID := rand.Int31()
		pkt := buildGetNext(c.community, reqID, current)
		if _, err := conn.Write(pkt); err != nil {
			return results, fmt.Errorf("write: %w", err)
		}

		buf := make([]byte, 4096)
		n, err := conn.Read(buf)
		if err != nil {
			return results, fmt.Errorf("read: %w", err)
		}

		vbs, err := parseResponse(buf[:n])
		if err != nil {
			return results, fmt.Errorf("parse: %w", err)
		}

		if len(vbs) == 0 {
			break
		}

		vb := vbs[0]
		// End conditions: OID outside our subtree, or end-of-mib marker.
		if !vb.OID.HasPrefix(rootOID) ||
			vb.Type == tagEndOfMibView ||
			vb.Type == tagNoSuchObject ||
			vb.Type == tagNoSuchInstance {
			break
		}

		results = append(results, vb)
		current = vb.OID
	}
	return results, nil
}

// ---- BER encoding helpers -------------------------------------------------

func berLength(n int) []byte {
	if n < 128 {
		return []byte{byte(n)}
	}
	if n < 256 {
		return []byte{0x81, byte(n)}
	}
	return []byte{0x82, byte(n >> 8), byte(n)}
}

func berSequence(tag byte, contents []byte) []byte {
	out := []byte{tag}
	out = append(out, berLength(len(contents))...)
	out = append(out, contents...)
	return out
}

func berInteger(v int64) []byte {
	// Encode as shortest two's-complement.
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(v))
	i := 0
	for i < 7 {
		if buf[i] == 0 && buf[i+1]&0x80 == 0 {
			i++
		} else if buf[i] == 0xff && buf[i+1]&0x80 != 0 {
			i++
		} else {
			break
		}
	}
	data := buf[i:]
	out := []byte{tagInteger}
	out = append(out, berLength(len(data))...)
	out = append(out, data...)
	return out
}

func berOctetString(v []byte) []byte {
	out := []byte{tagOctetString}
	out = append(out, berLength(len(v))...)
	out = append(out, v...)
	return out
}

func berNull() []byte {
	return []byte{tagNull, 0}
}

func berOID(oid OID) []byte {
	if len(oid) < 2 {
		return []byte{tagOID, 0}
	}
	// First two sub-identifiers are encoded as 40*X + Y.
	var enc []byte
	enc = appendSubID(enc, oid[0]*40+oid[1])
	for _, v := range oid[2:] {
		enc = appendSubID(enc, v)
	}
	out := []byte{tagOID}
	out = append(out, berLength(len(enc))...)
	out = append(out, enc...)
	return out
}

func appendSubID(buf []byte, v uint32) []byte {
	if v < 128 {
		return append(buf, byte(v))
	}
	// Multi-byte encoding, high bit set on all but last byte.
	var tmp [5]byte
	i := 4
	tmp[i] = byte(v & 0x7f)
	v >>= 7
	for v > 0 {
		i--
		tmp[i] = byte(v&0x7f) | 0x80
		v >>= 7
	}
	return append(buf, tmp[i:]...)
}

// ---- Packet building ------------------------------------------------------

func buildGetNext(community string, reqID int32, oid OID) []byte {
	// VarBind: SEQUENCE { oid, NULL }
	varbind := berSequence(tagSequence,
		append(berOID(oid), berNull()...))
	// VarBindList: SEQUENCE { varbind }
	varbindList := berSequence(tagSequence, varbind)
	// PDU: GetNextRequest { reqID, errorStatus=0, errorIndex=0, varbindList }
	pduContents := berInteger(int64(reqID))
	pduContents = append(pduContents, berInteger(0)...) // error status
	pduContents = append(pduContents, berInteger(0)...) // error index
	pduContents = append(pduContents, varbindList...)
	pdu := berSequence(tagGetNextPDU, pduContents)
	// Message: SEQUENCE { version=1 (SNMPv2c), community, pdu }
	msg := berInteger(1) // version 1 = SNMPv2c
	msg = append(msg, berOctetString([]byte(community))...)
	msg = append(msg, pdu...)
	return berSequence(tagSequence, msg)
}

// ---- BER decoding helpers -------------------------------------------------

type berReader struct {
	buf []byte
	pos int
}

func (r *berReader) remaining() int { return len(r.buf) - r.pos }

func (r *berReader) readTag() (byte, error) {
	if r.pos >= len(r.buf) {
		return 0, fmt.Errorf("eof reading tag")
	}
	t := r.buf[r.pos]
	r.pos++
	return t, nil
}

func (r *berReader) readLength() (int, error) {
	if r.pos >= len(r.buf) {
		return 0, fmt.Errorf("eof reading length")
	}
	b := r.buf[r.pos]
	r.pos++
	if b < 128 {
		return int(b), nil
	}
	numBytes := int(b & 0x7f)
	if numBytes > 4 || r.pos+numBytes > len(r.buf) {
		return 0, fmt.Errorf("bad length encoding")
	}
	var ln int
	for i := 0; i < numBytes; i++ {
		ln = (ln << 8) | int(r.buf[r.pos])
		r.pos++
	}
	return ln, nil
}

func (r *berReader) readTLV() (tag byte, value []byte, err error) {
	tag, err = r.readTag()
	if err != nil {
		return
	}
	ln, err := r.readLength()
	if err != nil {
		return
	}
	if r.pos+ln > len(r.buf) {
		err = fmt.Errorf("truncated value: need %d have %d", ln, r.remaining())
		return
	}
	value = r.buf[r.pos : r.pos+ln]
	r.pos += ln
	return
}

func decodeOID(data []byte) OID {
	if len(data) == 0 {
		return nil
	}
	oid := OID{uint32(data[0]) / 40, uint32(data[0]) % 40}
	var v uint32
	for _, b := range data[1:] {
		v = (v << 7) | uint32(b&0x7f)
		if b&0x80 == 0 {
			oid = append(oid, v)
			v = 0
		}
	}
	return oid
}

func decodeInteger(data []byte) int64 {
	if len(data) == 0 {
		return 0
	}
	var v int64
	if data[0]&0x80 != 0 {
		v = -1 // sign extend
	}
	for _, b := range data {
		v = (v << 8) | int64(b)
	}
	return v
}

// ---- Response parsing ------------------------------------------------------

func parseResponse(pkt []byte) ([]VarBind, error) {
	r := &berReader{buf: pkt}

	// Outer SEQUENCE (message wrapper)
	tag, msgBody, err := r.readTLV()
	if err != nil || tag != tagSequence {
		return nil, fmt.Errorf("not a SEQUENCE: tag=0x%02x err=%v", tag, err)
	}

	mr := &berReader{buf: msgBody}

	// version
	_, _, err = mr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("version: %w", err)
	}
	// community
	_, _, err = mr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("community: %w", err)
	}

	// PDU
	pduTag, pduBody, err := mr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("pdu: %w", err)
	}
	if pduTag != tagResponsePDU {
		return nil, fmt.Errorf("unexpected PDU tag 0x%02x", pduTag)
	}

	pr := &berReader{buf: pduBody}

	// request-id
	_, _, err = pr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("reqid: %w", err)
	}
	// error-status
	_, errStatData, err := pr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("errstatus: %w", err)
	}
	errStat := decodeInteger(errStatData)
	if errStat != 0 {
		return nil, fmt.Errorf("SNMP error status %d", errStat)
	}
	// error-index
	_, _, err = pr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("errindex: %w", err)
	}

	// VarBindList
	_, vblBody, err := pr.readTLV()
	if err != nil {
		return nil, fmt.Errorf("varbindlist: %w", err)
	}

	vr := &berReader{buf: vblBody}
	var results []VarBind
	for vr.remaining() > 0 {
		// Each VarBind is a SEQUENCE { oid, value }
		_, vbBody, err := vr.readTLV()
		if err != nil {
			break
		}
		vbr := &berReader{buf: vbBody}
		// OID
		_, oidData, err := vbr.readTLV()
		if err != nil {
			break
		}
		oid := decodeOID(oidData)
		// Value
		valTag, valData, err := vbr.readTLV()
		if err != nil {
			break
		}

		vb := VarBind{OID: oid, Type: valTag, Raw: valData}
		switch valTag {
		case tagInteger:
			vb.IntV = decodeInteger(valData)
		case tagOctetString:
			vb.StrV = string(valData)
		}
		results = append(results, vb)
	}
	return results, nil
}
