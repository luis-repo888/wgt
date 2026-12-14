package transport

import (
	"encoding/binary"
	"errors"
)

// 一条 WebSocket 消息承载一个或多个 WireGuard 包，每个包是一条记录：2 字节大端长度 + 包内容。
// 批量打包可以把系统调用、TLS 记录和 nginx 搬运次数降到原来的几十分之一。

const (
	recordHeaderSize = 2

	// MaxRecordSize 是单个包的上限，受 2 字节长度字段限制。
	MaxRecordSize = 1<<16 - 1

	// maxMessageSize 是发送端单条消息的上限，超过时拆成多条；接收端的读限制留有余量。
	maxMessageSize = 64 << 10

	// MaxMessageReadSize 是接收端允许的单条消息上限。
	MaxMessageReadSize = 256 << 10
)

var (
	ErrRecordTooLarge  = errors.New("packet too large for a record")
	ErrMalformedRecord = errors.New("malformed record")
)

// appendRecord 把一个包编码成记录追加到 dst。
func appendRecord(dst []byte, packet []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(packet)))
	return append(dst, packet...)
}

// NextRecord 从消息中取出第一个包，返回包内容和剩余部分；包内容直接引用 message 的内存。
func NextRecord(message []byte) (packet []byte, rest []byte, err error) {
	if len(message) < recordHeaderSize {
		return nil, nil, ErrMalformedRecord
	}

	size := int(binary.BigEndian.Uint16(message))
	end := recordHeaderSize + size
	if size == 0 || end > len(message) {
		return nil, nil, ErrMalformedRecord
	}

	return message[recordHeaderSize:end], message[end:], nil
}

// splitIntoMessages 把一批包编码成一条或多条消息，每条不超过 maxMessageSize。
// 返回的消息共用 scratch 的内存，scratch 为调用方复用的缓冲区。
func splitIntoMessages(scratch []byte, packets [][]byte) ([][]byte, []byte, error) {
	var messages [][]byte
	scratch = scratch[:0]
	messageStart := 0

	for _, packet := range packets {
		if len(packet) > MaxRecordSize {
			return nil, scratch, ErrRecordTooLarge
		}

		recordSize := recordHeaderSize + len(packet)
		if len(scratch)-messageStart+recordSize > maxMessageSize && len(scratch) > messageStart {
			messages = append(messages, scratch[messageStart:len(scratch):len(scratch)])
			messageStart = len(scratch)
		}

		scratch = appendRecord(scratch, packet)
	}

	if len(scratch) > messageStart {
		messages = append(messages, scratch[messageStart:])
	}

	return messages, scratch, nil
}
