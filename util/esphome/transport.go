package esphome

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/flynn/noise"
	pb "github.com/mycontroller-org/esphome_api/pkg/api"
	"google.golang.org/protobuf/proto"
)

type transport struct {
	net.Conn
	reader  *bufio.Reader
	tx, rx  *noise.CipherState
	mu      sync.Mutex
	timeout time.Duration
}

func dial(ctx context.Context, address, key string, timeout time.Duration) (*transport, error) {
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	t := &transport{Conn: conn, reader: bufio.NewReader(conn), timeout: timeout}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if key != "" {
		err = t.handshake(key)
	}
	if err == nil {
		err = t.send(&pb.HelloRequest{ClientInfo: "evcc", ApiVersionMajor: 1, ApiVersionMinor: 14})
	}
	if err == nil {
		var msg proto.Message
		msg, err = t.receive()
		if err == nil {
			hello, ok := msg.(*pb.HelloResponse)
			if !ok || hello.ApiVersionMajor != 1 {
				err = errors.New("incompatible ESPHome API hello")
			}
		}
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return t, nil
}

func (t *transport) write(data []byte) error {
	for len(data) > 0 {
		n, err := t.Conn.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (t *transport) writeFrame(data []byte) error {
	if len(data) > 65535 {
		return errors.New("ESPHome frame too large")
	}
	frame := make([]byte, 3, len(data)+3)
	frame[0] = 1
	binary.BigEndian.PutUint16(frame[1:], uint16(len(data)))
	return t.write(append(frame, data...))
}

func (t *transport) readFrame() ([]byte, error) {
	var header [3]byte
	if _, err := io.ReadFull(t.reader, header[:]); err != nil {
		return nil, err
	}
	if header[0] != 1 {
		return nil, errors.New("invalid ESPHome encrypted frame")
	}
	data := make([]byte, binary.BigEndian.Uint16(header[1:]))
	_, err := io.ReadFull(t.reader, data)
	return data, err
}

func (t *transport) handshake(key string) error {
	psk, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(psk) != 32 {
		return errors.New("encryption key must be base64 encoded 32 bytes")
	}
	hs, err := noise.NewHandshakeState(noise.Config{Pattern: noise.HandshakeNN, CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256), Initiator: true, Prologue: []byte("NoiseAPIInit\x00\x00"), PresharedKey: psk, PresharedKeyPlacement: 0})
	if err != nil {
		return err
	}
	if err = t.writeFrame(nil); err != nil {
		return err
	}
	hello, err := t.readFrame()
	if err != nil {
		return err
	}
	if len(hello) == 0 || hello[0] != 1 {
		return errors.New("unsupported ESPHome Noise protocol")
	}
	msg, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return err
	}
	if err = t.writeFrame(append([]byte{0}, msg...)); err != nil {
		return err
	}
	response, err := t.readFrame()
	if err != nil {
		return err
	}
	if len(response) == 0 || response[0] != 0 {
		return errors.New("ESPHome Noise handshake rejected")
	}
	_, t.tx, t.rx, err = hs.ReadMessage(nil, response[1:])
	if err != nil {
		return errors.New("ESPHome Noise authentication failed")
	}
	return nil
}

func (t *transport) send(msg proto.Message) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.SetWriteDeadline(time.Now().Add(t.timeout)); err != nil {
		return err
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	if len(data) > 65531 {
		return errors.New("ESPHome payload too large")
	}
	id := pb.TypeID(msg)
	if t.tx != nil {
		frame := make([]byte, 4, len(data)+4)
		binary.BigEndian.PutUint16(frame, uint16(id))
		binary.BigEndian.PutUint16(frame[2:], uint16(len(data)))
		encrypted, err := t.tx.Encrypt(nil, nil, append(frame, data...))
		if err != nil {
			return err
		}
		return t.writeFrame(encrypted)
	}
	frame := []byte{0}
	frame = binary.AppendUvarint(frame, uint64(len(data)))
	frame = binary.AppendUvarint(frame, id)
	return t.write(append(frame, data...))
}

func (t *transport) receive() (proto.Message, error) {
	var id uint64
	var data []byte
	if t.rx != nil {
		encrypted, err := t.readFrame()
		if err != nil {
			return nil, err
		}
		frame, err := t.rx.Decrypt(nil, nil, encrypted)
		if err != nil {
			return nil, err
		}
		if len(frame) < 4 || int(binary.BigEndian.Uint16(frame[2:])) != len(frame)-4 {
			return nil, errors.New("invalid ESPHome payload length")
		}
		id = uint64(binary.BigEndian.Uint16(frame))
		data = frame[4:]
	} else {
		b, err := t.reader.ReadByte()
		if err != nil {
			return nil, err
		}
		if b != 0 {
			return nil, errors.New("ESPHome requires encryption or sent invalid frame")
		}
		size, err := binary.ReadUvarint(t.reader)
		if err != nil {
			return nil, err
		}
		if size > 65535 {
			return nil, errors.New("ESPHome payload too large")
		}
		id, err = binary.ReadUvarint(t.reader)
		if err != nil {
			return nil, err
		}
		data = make([]byte, int(size))
		if _, err = io.ReadFull(t.reader, data); err != nil {
			return nil, err
		}
	}
	msg := pb.NewMessageByTypeID(id)
	if msg == nil {
		return nil, nil
	}
	if err := proto.Unmarshal(data, msg); err != nil {
		return nil, fmt.Errorf("ESPHome message %d: %w", id, err)
	}
	return msg, nil
}
