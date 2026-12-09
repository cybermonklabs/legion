"""The field_schema operation (catalogue README, "Operations").

Validate every supplied document that names a schema URI against that exact
URI, which may name a ``$defs`` target, whatever the document's role: the
kernel's ``schema_checks()`` covers the descriptors it withholds from
semantic handlers too. A document that is not strict JSON fails its
validation. The case accepts only when every such document validates; a
document without a schema URI is retained source bytes that this operation
does not judge. A case with no schema-bound document has nothing to validate
and is refused rather than accepted. The operation checks structure only: no
observations, no reasons and no item states.
"""

from . import kernel


@kernel.register("field_schema", "schema-validation")
def field_schema(inputs, component):
    checks = inputs.schema_checks()
    if not checks:
        raise ValueError("the case binds no document with a schema_uri, so field_schema has nothing to validate")
    return kernel.Result("accept" if all(check.valid for check in checks) else "reject")
