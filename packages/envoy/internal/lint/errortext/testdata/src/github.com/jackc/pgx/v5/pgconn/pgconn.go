package pgconn

type PgError struct {
	Code, ConstraintName, TableName, SchemaName, ColumnName string
	Message, Detail, Hint, Where, InternalQuery             string
}

func (e *PgError) Error() string { return e.Message }
