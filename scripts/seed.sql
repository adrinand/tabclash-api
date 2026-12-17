-- Idempotent local development seed data. Do not run against shared or production databases.
-- Four users, one group with owner/admin/member, and one invite link.

INSERT INTO users (id, name, email, leaderboard_opt_in, general_board_status)
VALUES
    ('01900000-0000-7000-8000-000000000001', 'Ana Owner', 'ana.owner@example.com', true, 'eligible'),
    ('01900000-0000-7000-8000-000000000002', 'Ben Admin', 'ben.admin@example.com', true, 'eligible'),
    ('01900000-0000-7000-8000-000000000003', 'Cara Member', 'cara.member@example.com', false, 'eligible'),
    ('01900000-0000-7000-8000-000000000004', 'Dani Guest', 'dani.guest@example.com', false, 'eligible')
ON CONFLICT DO NOTHING;

INSERT INTO groups (id, created_by, name, description)
VALUES (
    '01900000-0000-7000-8000-000000000101',
    '01900000-0000-7000-8000-000000000001',
    'Demo Group',
    'Local development group'
)
ON CONFLICT DO NOTHING;

INSERT INTO memberships (user_id, group_id, role)
VALUES
    ('01900000-0000-7000-8000-000000000001', '01900000-0000-7000-8000-000000000101', 'owner'),
    ('01900000-0000-7000-8000-000000000002', '01900000-0000-7000-8000-000000000101', 'admin'),
    ('01900000-0000-7000-8000-000000000003', '01900000-0000-7000-8000-000000000101', 'member')
ON CONFLICT DO NOTHING;

INSERT INTO invites (id, group_id, created_by, token, active)
VALUES (
    '01900000-0000-7000-8000-000000000201',
    '01900000-0000-7000-8000-000000000101',
    '01900000-0000-7000-8000-000000000001',
    'local-dev-invite',
    true
)
ON CONFLICT DO NOTHING;
