import type { DesignFinder } from '#lib/services/Universe.js';
import {
	BattleRecordSchema,
	BattleRecordTokenActionType,
	type BattleRecord
} from '#lib/types/cs-proto.js';
import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { Battle } from './Battle';

const designFinder = {
	getDesign: () => ({ spec: { shields: 50 } })
} as unknown as DesignFinder;

// a hit on token 2, leaving it with a number of ships
const hit = (damageDoneShields: number, quantity = 2) => ({
	type: BattleRecordTokenActionType.BEAM_FIRE,
	tokenNum: 1,
	targetNum: 2,
	target: { quantity },
	damageDoneShields
});

function shieldsByPhase(shieldRegenerationRate: number, rounds: ReturnType<typeof hit>[][]) {
	const record: BattleRecord = create(BattleRecordSchema, {
		num: 1,
		tokens: [
			{ num: 1, playerNum: 1, designNum: 1, startingQuantity: 1 },
			{ num: 2, playerNum: 2, designNum: 1, startingQuantity: 2, shieldRegenerationRate }
		],
		actionsPerRound: [{ actions: [] }, ...rounds.map((actions) => ({ actions }))]
	});
	const battle = new Battle(1, undefined, designFinder, record);
	return Array.from(
		{ length: battle.totalPhases + 1 },
		(_, phase) => battle.getTokenForPhase(2, phase)?.stackShields
	);
}

describe('Battle shields', () => {
	it('only go down without regeneration', () => {
		expect(shieldsByPhase(0, [[hit(40)], [hit(40)]])).toEqual([100, 60, 20]);
	});

	it('regenerate at the start of each round after the first', () => {
		expect(shieldsByPhase(0.1, [[hit(40), hit(10)], [hit(40)], [], [hit(0)]])).toEqual([
			100, 60, 50, 20, 40
		]);
	});

	it('regenerate up to full strength', () => {
		expect(shieldsByPhase(0.1, [[hit(5)], [hit(0)]])).toEqual([100, 95, 100]);
	});

	it('stay down once they are gone', () => {
		expect(shieldsByPhase(0.1, [[hit(100)], [hit(0)]])).toEqual([100, 0, 0]);
	});

	it('are lost with destroyed ships', () => {
		// 60 left on 2 ships is 30 on 1, and one ship regenerates 10% of 50
		expect(shieldsByPhase(0.1, [[hit(40, 1)], [hit(0, 1)]])).toEqual([100, 30, 35]);
	});
});
