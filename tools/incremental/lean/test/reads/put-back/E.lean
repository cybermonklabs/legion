@[extern c inline "shim_value(#1)"] opaque E.read (n : UInt32) : UInt32

@[noinline] def E.next (n : UInt32) : UInt32 := E.read n
