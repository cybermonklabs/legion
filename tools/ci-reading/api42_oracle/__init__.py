"""The offline API42 reference oracle, one module per operation family.

``kernel`` holds what every operation shares: strict JSON, RFC 8785
serialization, the verified bundle, the local draft 2020-12 validator, case
inputs, fixture resolution, results, comparison and the operation registry.
The kernel docstring documents the API used by operation modules.
Every other module registers
handlers with ``kernel.register`` when ``kernel.load_operation_modules()``
imports it. ``api-protocol-oracle.py`` beside this package is the command line.
"""
