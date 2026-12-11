use snforge_std::{
    ContractClassTrait, DeclareResultTrait, declare, start_cheat_block_timestamp,
    start_cheat_caller_address, stop_cheat_block_timestamp, stop_cheat_caller_address,
};
use starknet::ContractAddress;
use synthos_anchor::{ISynthosAnchorDispatcher, ISynthosAnchorDispatcherTrait};

fn owner_addr() -> ContractAddress {
    0x1111.try_into().unwrap()
}

fn relayer_addr() -> ContractAddress {
    0x2222.try_into().unwrap()
}

fn stranger_addr() -> ContractAddress {
    0x3333.try_into().unwrap()
}

fn deploy_anchor() -> ISynthosAnchorDispatcher {
    let contract = declare("SynthosAnchor").unwrap().contract_class();
    let chain_id: felt252 = 'synthos-mainnet-1';
    let calldata = array![chain_id, owner_addr().into(), relayer_addr().into()];
    let (contract_address, _) = contract.deploy(@calldata).unwrap();
    ISynthosAnchorDispatcher { contract_address }
}

#[test]
fn test_anchor_happy_path() {
    let dispatcher = deploy_anchor();
    assert_eq!(dispatcher.chain_id(), 'synthos-mainnet-1');
    assert_eq!(dispatcher.owner(), owner_addr());
    assert_eq!(dispatcher.relayer(), relayer_addr());
    assert_eq!(dispatcher.latest_height(), 0);

    start_cheat_caller_address(dispatcher.contract_address, relayer_addr());
    start_cheat_block_timestamp(dispatcher.contract_address, 1795000000);
    let block_hash: u256 = 0xabcdef123456;
    let app_hash: u256 = 0x999988887777;
    dispatcher.anchor(362000, block_hash, app_hash, 1794999990);
    stop_cheat_block_timestamp(dispatcher.contract_address);
    stop_cheat_caller_address(dispatcher.contract_address);

    assert_eq!(dispatcher.latest_height(), 362000);
    assert_eq!(dispatcher.anchor_count(), 1);
    let (h, a) = dispatcher.latest();
    assert_eq!(h, 362000);
    assert_eq!(a.block_hash, block_hash);
    assert_eq!(a.app_hash, app_hash);
    assert_eq!(a.block_time, 1794999990);
    assert_eq!(a.anchored_at, 1795000000);
}

#[test]
#[should_panic(expected: 'Not relayer')]
fn test_anchor_rejects_non_relayer() {
    let dispatcher = deploy_anchor();
    start_cheat_caller_address(dispatcher.contract_address, stranger_addr());
    dispatcher.anchor(100, 0x1234, 0x5678, 1794999990);
}

#[test]
#[should_panic(expected: 'Height not increasing')]
fn test_anchor_rejects_non_increasing_height() {
    let dispatcher = deploy_anchor();
    start_cheat_caller_address(dispatcher.contract_address, relayer_addr());
    dispatcher.anchor(100, 0x1234, 0x5678, 1794999990);
    dispatcher.anchor(100, 0x9999, 0x5678, 1794999995);
}

#[test]
#[should_panic(expected: 'Zero block hash')]
fn test_anchor_rejects_zero_hash() {
    let dispatcher = deploy_anchor();
    start_cheat_caller_address(dispatcher.contract_address, relayer_addr());
    dispatcher.anchor(100, 0, 0x5678, 1794999990);
}

#[test]
fn test_set_relayer_by_owner() {
    let dispatcher = deploy_anchor();
    start_cheat_caller_address(dispatcher.contract_address, owner_addr());
    dispatcher.set_relayer(stranger_addr());
    stop_cheat_caller_address(dispatcher.contract_address);
    assert_eq!(dispatcher.relayer(), stranger_addr());
}
