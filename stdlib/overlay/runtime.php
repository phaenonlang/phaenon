<?php

/**
 * Phaenon overlay: the process and its environment.
 */

/**
 * The last error PHP reported, null where there was none: its level,
 * message, file and line, and the backtrace of a fatal error where PHP
 * keeps one (fatal_error_backtraces, PHP 8.5).
 *
 * @return array{type: int, message: string, file: string, line: int, trace?: list<array<string, mixed>>}|null
 */
function error_get_last(): ?array {}

/**
 * @return ($name is null ? array<string, string> : string|false)
 */
function getenv(?string $name = null, bool $local_only = false): string|array|false {}

/**
 * @param-out list<resource> $pipes
 * @return resource|false
 */
function proc_open(array|string $command, array $descriptor_spec, &$pipes, ?string $cwd = null, ?array $env_vars = null, ?array $options = null) {}
