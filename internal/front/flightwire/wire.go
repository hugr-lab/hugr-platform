// Package flightwire reads the one thing the front needs from a Flight call's first message (spec 002): the label of
// the node that minted the handle the call names (duckdb-acl spec 134's addendum: a ticket's and a prepared
// statement's handle are `<label>.<random>`) - and, for a session's move (spec 040), whether the call begins a statement
// and which prepared statements the session holds. It reads a few protobuf fields and writes nothing:
//
//	DoGet                          Ticket{ticket} -> Any -> TicketStatementQuery{statement_handle} |
//	                               CommandPreparedStatementQuery{prepared_statement_handle}
//	GetFlightInfo / GetSchema /    FlightDescriptor{cmd} -> Any -> CommandPreparedStatementQuery |
//	PollFlightInfo                 CommandPreparedStatementUpdate {prepared_statement_handle}
//	DoPut / DoExchange             FlightData{flight_descriptor} -> as above
//	DoAction                       Action{type ClosePreparedStatement, body} -> Any ->
//	                               ActionClosePreparedStatementRequest{prepared_statement_handle}
package flightwire

import (
	"strings"

	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

// Prefix is how much of a first message is read: the descriptor or the ticket comes first and is small, a DoPut's
// batch after it is never looked at.
const Prefix = 64 << 10

// typePackage is the Flight SQL messages' package: an Any's type URL ends with `/<package>.<message>`, whatever comes
// before the last slash (protobuf's own Any::Is reads it so)
const typePackage = "arrow.flight.protocol.sql."

// field reads the length-delimited field `number` of a protobuf message - its last occurrence, as protobuf reads a
// singular field; false when it is absent or the message is not readable.
func field(msg []byte, number uint64) ([]byte, bool) {
	at := 0
	var found []byte
	ok := false
	for at < len(msg) {
		key, n := varint(msg[at:])
		if n == 0 {
			return nil, false
		}
		at += n
		switch key & 7 {
		case 0: // varint
			_, n := varint(msg[at:])
			if n == 0 {
				return nil, false
			}
			at += n
		case 1: // 64-bit
			at += 8
		case 5: // 32-bit
			at += 4
		case 2: // length-delimited
			length, n := varint(msg[at:])
			if n == 0 || length > uint64(len(msg)-at-n) {
				return nil, false
			}
			at += n
			if key>>3 == number {
				found, ok = msg[at:at+int(length)], true
			}
			at += int(length)
		default: // groups: not in Flight
			return nil, false
		}
	}
	if at > len(msg) { // a fixed-width field past the end
		return nil, false
	}
	return found, ok
}

func varint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

// anyOf reads an Any: its type's short name (after the Flight SQL prefix) and its value.
func anyOf(msg []byte) (string, []byte) {
	url, ok := field(msg, 1)
	if !ok {
		return "", nil
	}
	name := string(url)
	if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
		name = name[slash+1:]
	}
	if !strings.HasPrefix(name, typePackage) {
		return "", nil
	}
	value, _ := field(msg, 2)
	return strings.TrimPrefix(name, typePackage), value
}

// commandKind: the Flight SQL command a FlightDescriptor carries.
func commandKind(descriptor []byte) string {
	cmd, ok := field(descriptor, 2)
	if !ok {
		return ""
	}
	kind, _ := anyOf(cmd)
	return kind
}

// Begins says whether a call's first message begins a statement by its text - a query's, an update's, one to prepare -
// and so names nothing a node holds.
func Begins(method string, first []byte) bool {
	switch method {
	case "GetFlightInfo":
		return commandKind(first) == "CommandStatementQuery"
	case "DoPut":
		descriptor, ok := field(first, 1)
		return ok && commandKind(descriptor) == "CommandStatementUpdate"
	}
	return Prepares(method, first)
}

// Prepares says whether the call is CreatePreparedStatement.
func Prepares(method string, first []byte) bool {
	kind, ok := field(first, 1)
	return method == "DoAction" && ok && string(kind) == "CreatePreparedStatement"
}

// Prepared is the handle CreatePreparedStatement's answer hands out; empty when it has none. It reads the whole
// message: the statement's schema comes with the handle.
func Prepared(answer []byte) string {
	body, ok := field(answer, 1)
	if !ok {
		return ""
	}
	if kind, value := anyOf(body); kind == "ActionCreatePreparedStatementResult" {
		handle, _ := field(value, 1)
		return string(handle)
	}
	return ""
}

// commandHandle: the prepared statement's handle a FlightDescriptor's command names.
func commandHandle(descriptor []byte) []byte {
	cmd, ok := field(descriptor, 2)
	if !ok {
		return nil
	}
	switch kind, value := anyOf(cmd); kind {
	case "CommandPreparedStatementQuery", "CommandPreparedStatementUpdate":
		handle, _ := field(value, 1)
		return handle
	}
	return nil
}

// Label of the node that minted the handle a call's first message names; empty when it names none, or one without a
// label (a valid node label only).
func Label(method string, first []byte) string {
	return route.ConnectionLabel(Handle(method, first))
}

// Handle a call's first message names - a ticket's, a prepared statement's; empty when it names none.
func Handle(method string, first []byte) string {
	var handle []byte
	switch method {
	case "DoGet":
		// a statement's ticket is its handle; a prepared statement's is its command, as Flight SQL's server base
		// hands it out
		if ticket, ok := field(first, 1); ok {
			switch kind, value := anyOf(ticket); kind {
			case "TicketStatementQuery", "CommandPreparedStatementQuery":
				handle, _ = field(value, 1)
			}
		}
	case "GetFlightInfo", "GetSchema", "PollFlightInfo":
		handle = commandHandle(first)
	case "DoPut", "DoExchange":
		if descriptor, ok := field(first, 1); ok {
			handle = commandHandle(descriptor)
		}
	case "DoAction":
		if kind, ok := field(first, 1); ok && string(kind) == "ClosePreparedStatement" {
			if body, ok := field(first, 2); ok {
				if kind, value := anyOf(body); kind == "ActionClosePreparedStatementRequest" {
					handle, _ = field(value, 1)
				}
			}
		}
	}
	return string(handle)
}
