SECTIONS { . = 0x100000; .text : { *(.head) *(.text*) *(.rodata*) } /DISCARD/ : { *(.data*) *(.bss*) *(.comment) *(.note*) *(.eh_frame*) } }
