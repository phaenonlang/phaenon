<?php

/**
 * Phaenon overlay: time functions whose return type follows an argument.
 */

/**
 * @return ($as_float is true ? float : string)
 */
function microtime(bool $as_float = false): string|float {}

/**
 * @return ($as_number is true ? int : array{int, int})
 */
function hrtime(bool $as_number = false): array|int|float|false {}

/**
 * The parse report, false when nothing was parsed yet (PHPStan's shape).
 *
 * @return array{warning_count: int<0, max>, warnings: array<int, string>, error_count: int<0, max>, errors: array<int, string>}|false
 */
function date_get_last_errors(): array|false {}

/**
 * The interval between two dates: its days are a whole number (diff()).
 *
 * @return DateInterval&object{days: int}
 */
function date_diff(DateTimeInterface $baseObject, DateTimeInterface $targetObject, bool $absolute = false): DateInterval {}

// getTimezone() returns false only for an object created without its
// constructor having run; PHPStan types it DateTimeZone, and so does this.
// diff() gives an interval whose days PHP has counted (DateInterval).
interface DateTimeInterface
{
    public function getTimezone(): DateTimeZone {}

    /** @return DateInterval&object{days: int} */
    public function diff(DateTimeInterface $targetObject, bool $absolute = false): DateInterval;
}

class DateTime implements DateTimeInterface
{
    public function getTimezone(): DateTimeZone {}

    /** @return DateInterval&object{days: int} */
    public function diff(DateTimeInterface $targetObject, bool $absolute = false): DateInterval {}

    /**
     * @return array{warning_count: int<0, max>, warnings: array<int, string>, error_count: int<0, max>, errors: array<int, string>}|false
     */
    public static function getLastErrors(): array|false {}
}

class DateTimeImmutable implements DateTimeInterface
{
    public function getTimezone(): DateTimeZone {}

    /** @return DateInterval&object{days: int} */
    public function diff(DateTimeInterface $targetObject, bool $absolute = false): DateInterval {}

    /**
     * @return array{warning_count: int<0, max>, warnings: array<int, string>, error_count: int<0, max>, errors: array<int, string>}|false
     */
    public static function getLastErrors(): array|false {}
}

/**
 * The parts of an interval, which PHP keeps as properties it does not
 * declare: days is the whole number of days of an interval diff() made,
 * and false of any other.
 *
 * @property int $y
 * @property int $m
 * @property int $d
 * @property int $h
 * @property int $i
 * @property int $s
 * @property float $f
 * @property int $invert
 * @property int|false $days
 */
class DateInterval
{
}

/**
 * DatePeriod yields the class of its start date, as PHPStan declares it.
 *
 * @template-covariant TDate of DateTimeInterface
 * @template-covariant TEnd of ?DateTimeInterface
 * @template-covariant TRecurrences of ?int
 * @implements IteratorAggregate<int, TDate>
 * @implements Traversable<int, TDate>
 */
class DatePeriod implements IteratorAggregate
{
}
