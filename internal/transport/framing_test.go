package transport

import (
	"bytes"
	"errors"
	"testing"
)

func decodeAll(t *testing.T, message []byte) [][]byte {
	t.Helper()

	var packets [][]byte
	for len(message) > 0 {
		packet, rest, err := NextRecord(message)
		if err != nil {
			t.Fatalf("NextRecord() error = %v", err)
		}
		packets = append(packets, packet)
		message = rest
	}
	return packets
}

func TestSplitIntoMessagesRoundTrip(t *testing.T) {
	packets := [][]byte{[]byte("a"), bytes.Repeat([]byte{1}, 1420), []byte("ccc")}

	messages, _, err := splitIntoMessages(nil, packets)
	if err != nil {
		t.Fatalf("splitIntoMessages() error = %v", err)
	}

	if len(messages) != 1 {
		t.Fatalf("got %d messages, want 1", len(messages))
	}

	got := decodeAll(t, messages[0])
	if len(got) != len(packets) {
		t.Fatalf("decoded %d packets, want %d", len(got), len(packets))
	}
	for i := range packets {
		if !bytes.Equal(got[i], packets[i]) {
			t.Fatalf("packet %d mismatch", i)
		}
	}
}

func TestSplitIntoMessagesRespectsMaxSize(t *testing.T) {
	packet := bytes.Repeat([]byte{7}, 1420)
	packets := make([][]byte, 128)
	for i := range packets {
		packets[i] = packet
	}

	messages, _, err := splitIntoMessages(make([]byte, 0, 16), packets)
	if err != nil {
		t.Fatalf("splitIntoMessages() error = %v", err)
	}

	total := 0
	for _, message := range messages {
		if len(message) > maxMessageSize {
			t.Fatalf("message size %d exceeds %d", len(message), maxMessageSize)
		}
		total += len(decodeAll(t, message))
	}

	if total != len(packets) {
		t.Fatalf("decoded %d packets, want %d", total, len(packets))
	}

	if len(messages) < 2 {
		t.Fatalf("expected split into several messages, got %d", len(messages))
	}
}

func TestSplitIntoMessagesRejectsHugePacket(t *testing.T) {
	_, _, err := splitIntoMessages(nil, [][]byte{make([]byte, MaxRecordSize+1)})
	if !errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("error = %v, want ErrRecordTooLarge", err)
	}
}

func TestNextRecordRejectsMalformed(t *testing.T) {
	cases := map[string][]byte{
		"too short":       {0x00},
		"zero length":     {0x00, 0x00},
		"length overflow": {0x00, 0x05, 'a', 'b'},
	}

	for name, message := range cases {
		if _, _, err := NextRecord(message); !errors.Is(err, ErrMalformedRecord) {
			t.Errorf("%s: error = %v, want ErrMalformedRecord", name, err)
		}
	}
}
