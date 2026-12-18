<?php

declare(strict_types=1);

namespace App\Dnf;

interface Admission {}
interface Tagged {}
interface Audited {}

/**
 * A DNF type is PHP's own: its parentheses are no Phaenon syntax, and the
 * tag over it is lifted, or kept with its reason, as any other is.
 */
final class Gate
{
    /**
     * @param list<int>|(Admission&Tagged) $wider
     * @param (Admission&Tagged&Audited)|null $narrower
     * @param ?(Admission&Tagged) $nullable
     * @param ?(Admission&Tagged) $untyped
     */
    public function take(array|(Admission&Tagged) $wider, (Admission&Tagged)|null $narrower, (Admission&Tagged)|null $nullable, $untyped): void
    {
    }

    /**
     * @return ?(Admission&Tagged)
     */
    public function find(): (Admission&Tagged)|null
    {
        return null;
    }
}
