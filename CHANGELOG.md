# Changelog

mytuner follows [Semantic Versioning 2.0.0](https://semver.org). The GitHub releases have the notes of the earlier versions.

## 1.6.0

- The JSON report has `settings`: each server variable that the checks read, by name, with its `value` as SHOW GLOBAL VARIABLES prints it, its `source` from `performance_schema.variables_info` (absent when that table is not readable), and `restart` (true when the variable is not dynamic). On MariaDB, `restart` comes from `information_schema.SYSTEM_VARIABLES`. A program can read the current value of a variable there when no finding has a change for it.

## 1.5.0

- A `change` of kind `setting` has `source`: the `VARIABLE_SOURCE` of the current value in `performance_schema.variables_info`, such as `COMPILED`, `PERSISTED` or `COMMAND_LINE`. It is absent when mytuner cannot read that table.

## 1.4.0

- A finding of the JSON report can have a `change`: a variable with its current and suggested value, or a maintenance task. See "Changes and causes" in the README.
- A finding of the JSON report can have a `cause`: the ID of another finding whose change also fixes it.
- `innodb.buffer-pool-smaller-than-data` suggests a concrete `innodb_buffer_pool_size`: 1.25 × the InnoDB data and indexes, inside the memory budget.
- `innodb.read-efficiency-low` gets the cause `innodb.buffer-pool-smaller-than-data` when both findings are in the report.
