import { describe, expect, it } from 'vitest';
import {
	applyNoticeEvent,
	badgeLabel,
	defaultFilter,
	filterNotices,
	sortNotices,
	unreadCount,
	type Notice
} from './notifications.ts';

const notice = (extra: Partial<Notice> & { id: string }): Notice => ({
	key: `k-${extra.id}`,
	severity: 'warning',
	source: 'library',
	lastSeen: '2026-01-01 10:00:00.000Z',
	...extra
});

describe('unreadCount', () => {
	it('counts active notices the user has not read', () => {
		const notices = [
			notice({ id: 'a' }),
			notice({ id: 'b', readBy: ['me'] }),
			notice({ id: 'c', readBy: ['other'] }),
			notice({ id: 'd', resolved: '2026-01-02 00:00:00.000Z' })
		];
		expect(unreadCount(notices, 'me')).toBe(2);
		expect(unreadCount(notices, 'other')).toBe(2);
		expect(unreadCount([], 'me')).toBe(0);
	});
});

describe('filterNotices', () => {
	const notices = [
		notice({ id: 'a', severity: 'error', source: 'system' }),
		notice({ id: 'b', severity: 'info' }),
		notice({ id: 'c', resolved: '2026-01-02 00:00:00.000Z' })
	];
	const ids = (list: Notice[]) => list.map((n) => n.id);

	it('shows active notices by default', () => {
		expect(ids(filterNotices(notices, defaultFilter))).toEqual(['a', 'b']);
	});

	it('filters by state, severity and source', () => {
		expect(ids(filterNotices(notices, { ...defaultFilter, state: 'resolved' }))).toEqual(['c']);
		expect(ids(filterNotices(notices, { ...defaultFilter, state: 'all' }))).toEqual([
			'a',
			'b',
			'c'
		]);
		expect(ids(filterNotices(notices, { ...defaultFilter, severity: 'error' }))).toEqual(['a']);
		expect(ids(filterNotices(notices, { ...defaultFilter, source: 'system' }))).toEqual(['a']);
		expect(ids(filterNotices(notices, { ...defaultFilter, source: 'parts' }))).toEqual([]);
	});
});

describe('sortNotices', () => {
	it('puts severe notices first, then the most recent, without mutating', () => {
		const notices = [
			notice({ id: 'old-warning', lastSeen: '2026-01-01 00:00:00.000Z' }),
			notice({ id: 'info', severity: 'info', lastSeen: '2026-03-01 00:00:00.000Z' }),
			notice({ id: 'new-warning', lastSeen: '2026-02-01 00:00:00.000Z' }),
			notice({ id: 'error', severity: 'error', lastSeen: '2025-01-01 00:00:00.000Z' })
		];
		expect(sortNotices(notices).map((n) => n.id)).toEqual([
			'error',
			'new-warning',
			'old-warning',
			'info'
		]);
		expect(notices[0].id).toBe('old-warning');
	});
});

describe('applyNoticeEvent', () => {
	const list = [notice({ id: 'a' }), notice({ id: 'b' })];

	it('adds, replaces and removes', () => {
		expect(applyNoticeEvent(list, 'create', notice({ id: 'c' })).map((n) => n.id)).toEqual([
			'a',
			'b',
			'c'
		]);
		const updated = applyNoticeEvent(list, 'update', notice({ id: 'a', title: 'new' }));
		expect(updated.filter((n) => n.id === 'a')).toHaveLength(1);
		expect(updated.find((n) => n.id === 'a')?.title).toBe('new');
		expect(applyNoticeEvent(list, 'delete', notice({ id: 'a' })).map((n) => n.id)).toEqual(['b']);
	});
});

describe('badgeLabel', () => {
	it('hides zero and caps large counts', () => {
		expect(badgeLabel(0)).toBe('');
		expect(badgeLabel(7)).toBe('7');
		expect(badgeLabel(100)).toBe('99+');
	});
});
