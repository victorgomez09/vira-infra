use openport::Port;

pub fn get_random_port() -> Port {
    return openport::pick_unused_port(1024..65535).unwrap();
}