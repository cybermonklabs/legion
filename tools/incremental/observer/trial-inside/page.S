# The page: every call that is recorded inside goes through `pass`, and the kernel lets nothing else by.
.section .head,"ax"
.globl _start
_start: .ascii "INSIDE01"
.org 0x10
.globl pass_at
pass_at: syscall
  ret
.org 0x20
.globl plain_at
plain_at: syscall
  ret
.org 0x40
  jmp entry_c
.org 0x50
  jmp entry_go
.org 0x60
  jmp boot2
.org 0x80
.macro SAVE
  push %rcx
  push %r9
  push %r8
  push %r10
  push %rdx
  push %rsi
  push %rdi
  push %rax
  mov %rsp,%rdi
  push %rbx
  mov %rsp,%rbx
  and $-16,%rsp
  call core
  mov %rbx,%rsp
  pop %rbx
  add $8,%rsp
  pop %rdi
  pop %rsi
  pop %rdx
  pop %r10
  pop %r8
  pop %r9
  pop %rcx
.endm
# On the program's own stack, behind the 128 bytes that a function may use below it. rcx: where to go on. The kernel destroys rcx and r11 in each call.
entry_c:
  lea -128(%rsp),%rsp
  SAVE
  lea 128(%rsp),%rsp
  jmp *%rcx
# On a stack of ours: a goroutine has too little left.
entry_go:
  xor %r11d,%r11d
1: lock btsq %r11,0x110000
  jnc 2f
  inc %r11d
  and $63,%r11d
  pause
  jmp 1b
2: shl $12,%r11
  lea 0x112000(%r11),%r11
  mov %rsp,-8(%r11)
  lea -8(%r11),%rsp
  SAVE
  mov %rsp,%r11
  sub $0x111000,%r11
  shr $12,%r11
  mov (%rsp),%rsp
  lock btrq %r11,0x110000
  jmp *%rcx
# Comes from boot1 with the memfd in r8 and six registers on the stack.
boot2:
  push %r8
  mov $0x110000,%edi
  mov $0x41000,%esi
  mov $3,%edx
  mov $0x100022,%r10d
  mov $-1,%r8
  xor %r9d,%r9d
  mov $9,%eax
  syscall
  cmp $0x110000,%rax
  jne bad
  mov $0x110000,%edi # a process that this one forks finds nothing here: it is another one, and its first call has to stop
  mov $0x1000,%esi
  mov $18,%edx
  mov $28,%eax
  syscall
  test %eax,%eax
  jnz bad
  movabs $0x200000000000,%rdi
  mov $SHAREDLEN,%rsi
  mov $3,%edx
  mov $0x100001,%r10d
  mov (%rsp),%r8
  mov $0x4000,%r9d
  mov $9,%eax
  syscall
  movabs $0x200000000000,%rcx
  cmp %rcx,%rax
  jne bad
  pop %rdi
  mov $3,%eax
  syscall
  pop %r9
  pop %r8
  pop %r10
  pop %rdx
  pop %rsi
  pop %rdi
  lea 128(%rsp),%rsp
  mov $0x0ffffff1,%eax
  syscall
  jmp *0x110010
bad: ud2
