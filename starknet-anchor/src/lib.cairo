use starknet::ContractAddress;

#[derive(Drop, Serde, starknet::Store, Copy, PartialEq, Debug)]
pub struct Anchor {
    pub block_hash: u256,
    pub app_hash: u256,
    pub block_time: u64,
    pub anchored_at: u64,
}

#[starknet::interface]
pub trait ISynthosAnchor<TContractState> {
    fn chain_id(self: @TContractState) -> felt252;
    fn owner(self: @TContractState) -> ContractAddress;
    fn relayer(self: @TContractState) -> ContractAddress;
    fn latest_height(self: @TContractState) -> u64;
    fn anchor_count(self: @TContractState) -> u64;
    fn get_anchor(self: @TContractState, height: u64) -> Anchor;
    fn latest(self: @TContractState) -> (u64, Anchor);
    fn anchor(
        ref self: TContractState,
        height: u64,
        block_hash: u256,
        app_hash: u256,
        block_time: u64,
    );
    fn set_relayer(ref self: TContractState, new_relayer: ContractAddress);
    fn transfer_ownership(ref self: TContractState, new_owner: ContractAddress);
}

#[starknet::contract]
pub mod SynthosAnchor {
    use core::num::traits::Zero;
    use starknet::storage::{
        Map, StorageMapReadAccess, StorageMapWriteAccess, StoragePointerReadAccess,
        StoragePointerWriteAccess,
    };
    use starknet::{ContractAddress, get_block_timestamp, get_caller_address};
    use super::{Anchor, ISynthosAnchor};

    #[storage]
    struct Storage {
        chain_id: felt252,
        owner: ContractAddress,
        relayer: ContractAddress,
        latest_height: u64,
        anchor_count: u64,
        anchors: Map<u64, Anchor>,
    }

    #[event]
    #[derive(Drop, starknet::Event)]
    pub enum Event {
        Anchored: Anchored,
        RelayerChanged: RelayerChanged,
        OwnerChanged: OwnerChanged,
    }

    #[derive(Drop, starknet::Event)]
    pub struct Anchored {
        #[key]
        pub height: u64,
        pub block_hash: u256,
        pub app_hash: u256,
        pub block_time: u64,
    }

    #[derive(Drop, starknet::Event)]
    pub struct RelayerChanged {
        #[key]
        pub relayer: ContractAddress,
    }

    #[derive(Drop, starknet::Event)]
    pub struct OwnerChanged {
        #[key]
        pub owner: ContractAddress,
    }

    pub mod Errors {
        pub const NOT_OWNER: felt252 = 'Not owner';
        pub const NOT_RELAYER: felt252 = 'Not relayer';
        pub const HEIGHT_NOT_INCREASING: felt252 = 'Height not increasing';
        pub const ZERO_HASH: felt252 = 'Zero block hash';
        pub const ZERO_ADDRESS: felt252 = 'Zero address';
    }

    #[constructor]
    fn constructor(
        ref self: ContractState,
        chain_id: felt252,
        initial_owner: ContractAddress,
        initial_relayer: ContractAddress,
    ) {
        assert(!initial_owner.is_zero(), Errors::ZERO_ADDRESS);
        let relayer = if initial_relayer.is_zero() {
            initial_owner
        } else {
            initial_relayer
        };
        self.chain_id.write(chain_id);
        self.owner.write(initial_owner);
        self.relayer.write(relayer);
        self.emit(OwnerChanged { owner: initial_owner });
        self.emit(RelayerChanged { relayer });
    }

    #[abi(embed_v0)]
    impl SynthosAnchorImpl of ISynthosAnchor<ContractState> {
        fn chain_id(self: @ContractState) -> felt252 {
            self.chain_id.read()
        }

        fn owner(self: @ContractState) -> ContractAddress {
            self.owner.read()
        }

        fn relayer(self: @ContractState) -> ContractAddress {
            self.relayer.read()
        }

        fn latest_height(self: @ContractState) -> u64 {
            self.latest_height.read()
        }

        fn anchor_count(self: @ContractState) -> u64 {
            self.anchor_count.read()
        }

        fn get_anchor(self: @ContractState, height: u64) -> Anchor {
            self.anchors.read(height)
        }

        fn latest(self: @ContractState) -> (u64, Anchor) {
            let h = self.latest_height.read();
            (h, self.anchors.read(h))
        }

        fn anchor(
            ref self: ContractState,
            height: u64,
            block_hash: u256,
            app_hash: u256,
            block_time: u64,
        ) {
            assert(get_caller_address() == self.relayer.read(), Errors::NOT_RELAYER);
            assert(height > self.latest_height.read(), Errors::HEIGHT_NOT_INCREASING);
            assert(block_hash != 0, Errors::ZERO_HASH);

            let entry = Anchor {
                block_hash,
                app_hash,
                block_time,
                anchored_at: get_block_timestamp(),
            };
            self.anchors.write(height, entry);
            self.latest_height.write(height);
            self.anchor_count.write(self.anchor_count.read() + 1);

            self.emit(Anchored { height, block_hash, app_hash, block_time });
        }

        fn set_relayer(ref self: ContractState, new_relayer: ContractAddress) {
            assert(get_caller_address() == self.owner.read(), Errors::NOT_OWNER);
            assert(!new_relayer.is_zero(), Errors::ZERO_ADDRESS);
            self.relayer.write(new_relayer);
            self.emit(RelayerChanged { relayer: new_relayer });
        }

        fn transfer_ownership(ref self: ContractState, new_owner: ContractAddress) {
            assert(get_caller_address() == self.owner.read(), Errors::NOT_OWNER);
            assert(!new_owner.is_zero(), Errors::ZERO_ADDRESS);
            self.owner.write(new_owner);
            self.emit(OwnerChanged { owner: new_owner });
        }
    }
}
