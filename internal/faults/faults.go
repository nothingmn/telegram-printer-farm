// Package faults turns the printer's own attention code into a sentence a person
// reading a phone can act on.
//
// A Buddy-firmware printer that stops to ask something publishes a dialog: a code,
// sometimes its own title and text, and the buttons it offers. On an MK4 the words
// are usually absent — the machine sends /dialog/code and /dialog/buttons and
// nothing else — so the only thing left to read is a five-digit number.
//
// The number is structured, and Prusa documents it: XX is the printer, Y the
// category, ZZ the specific fault. This package keys on the last three digits, so
// one table answers for every model that shares a fault, and it says what the fault
// means in this module's own words rather than quoting Prusa's licensed text.
//
// Nothing here branches on a message: the code decides, and a code this table does
// not know is not guessed at. It is carried through with a link to Prusa's own
// article for it, which is the same page the printer's QR code opens.
package faults

import (
	"fmt"
	"strings"
)

// HelpPrefix is where Prusa publishes one article per code. A printer's own QR code
// opens the same address, and an operator can type the number into it.
const HelpPrefix = "https://help.prusa3d.com/en/"

// known is the faults worth a sentence in a farm's chat.
//
// The key is the last three digits of the code: category and fault. It is written
// with the specific fault and not the whole number so that a MINI, an MK4, an XL and
// a Core One all read the same sentence for the same fault.
//
// Every entry here comes from Prusa's published table; the sentence is this
// module's description of it, written for somebody looking at a phone.
var known = map[string]string{
	"101": "the filament is stuck — unload it and load it again",
	"109": "the steel sheet isn't on the bed",
	"201": "the bed isn't heating — check its heater and thermistor",
	"202": "the hotend isn't heating — check its heater and thermistor",
	"203": "the bed isn't holding its temperature — check the thermistor",
	"301": "it can't home the Z axis — the loadcell or sensor may be failing",
	"401": "it can't register with Prusa Connect",
	"801": "the self-test was never finished",
	"803": "the G-code isn't fully compatible with this printer",
	"804": "no filament is loaded",
	"805": "the filament doesn't match what the G-code asks for",
	"806": "it is asking whether to unload the filament it found",
	"807": "there is a problem with the file",
	"808": "power was lost and the bed cooled — check the print before carrying on",
	"809": "crash recovery: an axis ran too long",
	"810": "crash recovery: an axis ran too short",
	"811": "crash recovery: repeated collisions",
	"812": "crash recovery: it can't home the printer",
	"816": "the print fan isn't spinning",
	"817": "heating was switched off after a long idle",
	"818": "the hotend temperature doesn't match what was asked for",
	"819": "nozzle heating timed out",
	"820": "the steppers were switched off after a long idle",
}

// Suffix is the part of a code this package knows: category and fault, the last
// three digits of the five. A code that is not five digits has no suffix, and a
// caller treats it as unknown rather than guessing at it.
func Suffix(code string) (string, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 5 {
		return "", false
	}

	for _, digit := range code {
		if digit < '0' || digit > '9' {
			return "", false
		}
	}

	return code[2:], true
}

// Say answers what a code means, in this module's words. The second answer is false
// for a code this table does not carry, which is a fault worth showing and not worth
// inventing a sentence for.
func Say(code string) (string, bool) {
	suffix, ok := Suffix(code)
	if !ok {
		return "", false
	}

	said, found := known[suffix]

	return said, found
}

// Help is the address of Prusa's own article for a code, or empty for something that
// is not a code.
func Help(code string) string {
	if _, ok := Suffix(code); !ok {
		return ""
	}

	return HelpPrefix + strings.TrimSpace(code)
}

// filament is the faults whose question is about the filament the machine has or has
// not got: the one that is stuck, the one that is missing, the one that is not what
// the G-code asks for, and the one it found where it expected none.
//
// They are here rather than in the table above because the table answers what a fault
// reads as, and this answers what its answer does: on an MK4 the question offers
// "Change", "Ok" and "Abort", and only the first of them begins a change of filament.
// A module that watched the button alone would never see one on the machine that
// raises these, because the button says only "Change".
var filament = map[string]bool{
	"101": true,
	"804": true,
	"805": true,
	"806": true,
}

// AsksForFilament reports whether a code's question is about filament — whether
// answering it means unloading, loading or swapping what is in the machine — and
// false for a code this build does not carry.
func AsksForFilament(code string) bool {
	suffix, known := Suffix(code)
	if !known {
		return false
	}

	return filament[suffix]
}

// Sentence is the whole thing a person reads about one attention code: what it
// means, the number itself so it can be looked up or quoted to support, the buttons
// the machine is offering, and the article when the meaning is not in this table.
//
// machine is the printer's own wording when the firmware sent any, and it wins over
// this table: the machine is describing the fault it is actually in.
func Sentence(code, machine string, buttons []string) string {
	code = strings.TrimSpace(code)
	machine = strings.TrimSpace(machine)

	meaning, recognised := Say(code)

	said := ""

	switch {
	case machine != "":
		// The machine is describing the fault it is actually in, which is more
		// specific than this table can be: it may name the spool and both materials.
		said = machine
	case recognised:
		said = meaning
	case code != "":
		said = "the printer is asking you something"
	default:
		said = "a dialog is waiting on the machine"
	}

	if code != "" {
		said += fmt.Sprintf(" (%s)", code)
	}

	if len(buttons) > 0 {
		said += " · " + strings.Join(buttons, " / ")
	}

	// A recognised code needs no article: the sentence already says what it means. An
	// unrecognised one keeps the number and gains the page the printer's QR opens.
	if !recognised {
		if link := Help(code); link != "" {
			said += " · " + link
		}
	}

	return said
}
