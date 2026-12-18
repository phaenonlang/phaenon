<?php

declare(strict_types=1);

namespace App\Tuples;

interface Admission {}
interface GateError {}
interface Tagged {}

/**
 * Positional shapes are tuples whatever their first entry is (design/
 * collections.md §2.4). A spelling the parser would refuse is not written,
 * and its tag stays with a note: the docblock reader takes `?int|string`,
 * which PHPStan does not, and the spelling keeps the `?` it cannot have.
 */
final class Gate
{
    public function __construct(private readonly Admission|GateError $outcome)
    {
    }

    /**
     * @return array{Admission|GateError, string}
     */
    public function gate(): array
    {
        return [$this->outcome, 'x'];
    }

    /**
     * @param array{int|string, string} $union
     * @param list<array{Admission&Tagged, string}> $intersections
     * @param array{(Admission&Tagged)|null, string} $dnf
     * @param array{?int, string} $nullable
     * @param array{array{int|string, string}, int} $nested
     * @param array{\Closure(int): string, int} $closure
     * @param array{list<int>, string}|null $maybe
     */
    public function take(array $union, array $intersections, array $dnf, array $nullable, array $nested, array $closure, ?array $maybe): void
    {
    }

    /**
     * @param ?int|string $key
     */
    public function refused(int|string|null $key): void
    {
    }
}

/**
 * @template T of ?\Countable|\Stringable
 * @param T $value
 * @return T
 */
function same($value)
{
    return $value;
}
