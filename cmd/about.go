package main

// The about screen.
//
// Windows 10 build 1511 and later support ANSI colour in the console, but only
// once virtual terminal processing is enabled - and it is not on by default in
// cmd.exe. So colour is opt-in at runtime (see color_windows.go) and every
// sequence degrades to plain text if the terminal cannot handle it.

import (
	"fmt"
	"os"
	"strings"
)

// Superman's palette: the shield is red on yellow, the suit blue and red.
const (
	cReset  = "\033[0m"
	cBold   = "\033[1m"
	cBlue   = "\033[38;5;27m"  // suit blue
	cRed    = "\033[38;5;196m" // cape red
	cYellow = "\033[38;5;226m" // shield yellow
	cGrey   = "\033[38;5;245m"
	cWhite  = "\033[97m"
)

// colorEnabled reports whether to emit ANSI sequences.
//
// NO_COLOR is respected because it is the convention, and piping to a file
// should not fill it with escape codes.
func colorEnabled() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	// Not a terminal (piped or redirected) => no colour.
	if fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return enableVirtualTerminal()
}

type painter struct{ on bool }

func (p painter) c(color, s string) string {
	if !p.on {
		return s
	}
	return color + s + cReset
}

// banner renders the wordmark: blue letters, red shield, yellow diamond.
func banner(p painter) string {
	var b strings.Builder

	shield := []string{
		`   ▄████████▄   `,
		`  ██████████████ `,
		`  ███  ▄██▄  ███ `,
		`  ███ ██████ ███ `,
		`   ███▀ ██ ▀███  `,
		`    ▀███▄▄▄███▀  `,
		`      ▀█████▀    `,
		`        ▀▀       `,
	}
	// The S sits inside the shield: yellow field, red S.
	shieldColors := []string{cRed, cRed, cYellow, cYellow, cYellow, cRed, cRed, cRed}

	word := []string{
		`                                                                    `,
		` ███████╗██╗   ██╗██████╗ ███████╗██████╗ ███╗   ███╗ █████╗ ███╗   ██╗`,
		` ██╔════╝██║   ██║██╔══██╗██╔════╝██╔══██╗████╗ ████║██╔══██╗████╗  ██║`,
		` ███████╗██║   ██║██████╔╝█████╗  ██████╔╝██╔████╔██║███████║██╔██╗ ██║`,
		` ╚════██║██║   ██║██╔═══╝ ██╔══╝  ██╔══██╗██║╚██╔╝██║██╔══██║██║╚██╗██║`,
		` ███████║╚██████╔╝██║     ███████╗██║  ██║██║ ╚═╝ ██║██║  ██║██║ ╚████║`,
		` ╚══════╝ ╚═════╝ ╚═╝     ╚══════╝╚═╝  ╚═╝╚═╝     ╚═╝╚═╝  ╚═╝╚═╝  ╚═══╝`,
		`                                                                    `,
	}
	// SUPER in blue, MAN in red - the suit and the cape.
	for i, line := range word {
		if i < len(shield) {
			b.WriteString(p.c(shieldColors[i], shield[i]))
		} else {
			b.WriteString(strings.Repeat(" ", 17))
		}
		b.WriteString(colourWord(p, line))
		b.WriteString("\n")
	}
	return b.String()
}

// colourWord splits each line at the SUPER/MAN boundary so the wordmark reads
// blue then red, like the suit.
func colourWord(p painter, line string) string {
	if !p.on {
		return line
	}
	runes := []rune(line)
	// SUPER occupies exactly 42 cells in this figlet block: a leading space
	// plus S(8) U(9) P(8) E(8) R(8). Splitting anywhere else slices a letter
	// in half and the two colours bleed into each other.
	const split = 42
	if len(runes) <= split {
		return cBlue + line + cReset
	}
	return cBlue + string(runes[:split]) + cReset + cRed + string(runes[split:]) + cReset
}

func cmdAbout(args []string) {
	p := painter{on: colorEnabled()}

	fmt.Println()
	fmt.Print(banner(p))
	fmt.Println()
	fmt.Printf("   %s   %s\n",
		p.c(cYellow+cBold, "version "+version),
		p.c(cGrey, "your AI thinks, cheap workers type"))
	fmt.Println()
	fmt.Printf("   %s %s\n", p.c(cGrey, "Built by"), p.c(cWhite+cBold, "Vishnu"))
	fmt.Println()

	fmt.Println(p.c(cBlue, "   ────────────────────────────────────────────────────────"))
	fmt.Println()
	fmt.Println("   Your main AI decides what to change and writes a precise")
	fmt.Println("   instruction. Cheap local or API workers do the writing.")
	fmt.Println("   Your tests decide whether it was right.")
	fmt.Println()
	fmt.Printf("   %s fewer tokens on your paid model, because it never\n",
		p.c(cYellow+cBold, "~78%"))
	fmt.Println("   writes the code and never hunts for the file.")
	fmt.Println()

	if cfg, err := LoadConfig(); err == nil {
		fmt.Println(p.c(cBlue, "   ────────────────────────────────────────────────────────"))
		fmt.Println()
		fmt.Printf("   %s  %s\n", p.c(cGrey, "worker "), WorkerDescription(cfg))
		if n := len(cfg.ActiveWorkers()); n > 1 {
			fmt.Printf("   %s  %s\n", p.c(cGrey, "       "),
				p.c(cYellow, fmt.Sprintf("%d workers competing on each edit", n)))
		}
		guide := p.c(cRed, "not configured")
		for _, pr := range byWeight(cfg.Providers) {
			if pr.Enabled && strings.TrimSpace(pr.APIKey) != "" {
				guide = pr.Name + p.c(cGrey, "  ("+pr.Model+")")
				break
			}
		}
		fmt.Printf("   %s  %s\n", p.c(cGrey, "guide  "), guide)
		fmt.Printf("   %s  %s\n", p.c(cGrey, "budget "), cfg.BudgetStatus())
		fmt.Println()
	}

	fmt.Println(p.c(cBlue, "   ────────────────────────────────────────────────────────"))
	fmt.Println()
	fmt.Println(p.c(cGrey, "   Standing on open source:"))
	fmt.Println(p.c(cGrey, "     graphify   github.com/safishamsi/graphify   MIT"))
	fmt.Println(p.c(cGrey, "     ollama     ollama.com"))
	fmt.Println()
}
