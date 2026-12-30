import E

@[extern c inline "shim_value(#1)"] opaque D.read (n : UInt32) : UInt32

@[noinline] def D.next (n : UInt32) : UInt32 := D.read n
