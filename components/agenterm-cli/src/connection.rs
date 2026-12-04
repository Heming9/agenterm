//! Shared connection lifecycle for plain output and the interactive UI.
use crate::{
    protocol::{self, Address, Result, Token},
    storage,
    terminal::Manager,
    transport,
    ui::{self, ConnectionMode, Event, Reporter},
};
use std::{
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    time::Instant,
};

fn invalid_invitation(error: String) -> String {
    protocol::describe_error(protocol::error_code::INVALID_INVITATION, &error)
}

fn temporary_mode_required() -> String {
    protocol::describe_error(
        protocol::error_code::TEMPORARY_MODE_REQUIRED,
        ui::tr("connection.mode.temporary.required"),
    )
}

pub fn connection_target(address: &Address) -> Address {
    let mut target = address.clone();
    target.scheme = if address.secure() { "wss" } else { "ws" }.into();
    target.path = address.path.rsplit_once("/c/").unwrap().0.to_string() + "/client";
    target
}

pub fn target_address(value: &str) -> Result<Address> {
    if value.starts_with("Agenterm_") {
        Ok(Token::decode(value).map_err(invalid_invitation)?.address)
    } else {
        Ok(connection_target(
            &protocol::connection_address(value).map_err(invalid_invitation)?,
        ))
    }
}

pub fn authorization(
    value: &str,
    requested: Option<ConnectionMode>,
) -> Result<(Address, Option<ConnectionMode>)> {
    let (target, temporary_only) = if value.starts_with("Agenterm_") {
        let token = Token::decode(value).map_err(invalid_invitation)?;
        (token.address, token.temporary_only)
    } else {
        let address = protocol::connection_address(value).map_err(invalid_invitation)?;
        (
            connection_target(&address),
            transport::invitation_temporary_only(&address)?,
        )
    };
    let allowed = if temporary_only {
        if requested == Some(ConnectionMode::Persistent) {
            return Err(temporary_mode_required());
        }
        Some(ConnectionMode::Temporary)
    } else {
        requested
    };
    Ok((target, allowed))
}

pub fn display_address(value: &str) -> Result<String> {
    if value.starts_with("Agenterm_") {
        Ok(Token::decode(value)
            .map_err(invalid_invitation)?
            .connection_url())
    } else {
        Ok(target_address(value)?.url())
    }
}

pub fn run(
    value: &str,
    mode: ConnectionMode,
    stopped: Arc<AtomicBool>,
    reporter: Reporter,
    register_link: bool,
) -> Result<()> {
    let started = Instant::now();
    if stopped.load(Ordering::SeqCst) {
        return Ok(());
    }
    let temporary = mode == ConnectionMode::Temporary;
    let reserve = |address: &Address| (!temporary).then(|| storage::lock(address)).transpose();
    let (token, reservation, validation_elapsed) = if value.starts_with("Agenterm_") {
        let token = Token::decode(value).map_err(invalid_invitation)?;
        if token.temporary_only && !temporary {
            return Err(temporary_mode_required());
        }
        let reservation = reserve(&token.address)?;
        (token, reservation, None)
    } else {
        let address = protocol::connection_address(value).map_err(invalid_invitation)?;
        let target = connection_target(&address);
        let reservation = reserve(&target)?;
        if stopped.load(Ordering::SeqCst) {
            return Ok(());
        }
        let validation_started = Instant::now();
        let token = transport::redeem(&address)?;
        if token.address.url() != target.url() {
            return Err(protocol::describe_error(
                protocol::error_code::INVALID_RESPONSE,
                "connection URL resolved to a different server",
            ));
        }
        if token.temporary_only && !temporary {
            return Err(temporary_mode_required());
        }
        (token, reservation, Some(validation_started.elapsed()))
    };
    if !stopped.load(Ordering::SeqCst) {
        reporter.connecting(&token);
    }
    if let Some(elapsed) = validation_elapsed {
        reporter.send(Event::Redeemed {
            token: token.clone(),
            elapsed,
        });
    }
    if stopped.load(Ordering::SeqCst) {
        return Ok(());
    }
    let workspace = temporary.then(storage::installer_workspace).flatten();
    let manager = Manager::with_reporter(stopped.clone(), reporter, temporary, workspace);
    let result = transport::run(&token, &manager, &stopped, started, register_link);
    manager.close();
    drop(reservation);
    result
}
