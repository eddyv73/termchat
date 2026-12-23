// termchat — POC de chat de consola, de IP a IP.
//
//	termchat -listen :7777 -name eddy
//	termchat -connect 192.168.1.20:7777 -name ana
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
)

func main() {
	listen := flag.String("listen", "", "escuchar en esta dirección, p. ej. :7777")
	connect := flag.String("connect", "", "conectar a host:puerto")
	name := flag.String("name", os.Getenv("USER"), "tu nombre visible")
	flag.Parse()

	if (*listen == "") == (*connect == "") {
		fmt.Fprintln(os.Stderr, "uso: termchat -listen :7777 | -connect host:7777 [-name nombre]")
		os.Exit(2)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var p *tea.Program
	link := NewLink(*name, func(m any) { p.Send(m) })
	p = tea.NewProgram(newModel(*name, link))

	if *listen != "" {
		if err := link.Listen(ctx, *listen); err != nil {
			fmt.Fprintln(os.Stderr, "no se pudo escuchar:", err)
			os.Exit(1)
		}
	} else {
		link.Dial(ctx, *connect)
	}

	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
